import { ModerationConfirm, useLiftsOwnMute, useMayModerate, useMayModerateIn } from '../Moderation';
// The voice section. Every state says what is true: not set up, not in voice,
// connecting, connected, reconnecting, unavailable, or stopped with the reason.
// It also holds the screen share (issue #444): sharing, with what sound, why a
// share ended, and watching someone else's.
//
// It is the strip across the bottom of the lobby (issue #536): where you are,
// whether the microphone is captured and whether you transmit, who is in
// voice, and the controls. Less used choices are under Voice options. The
// watch view is drawn into the lobby's stage with a portal, so it is still
// this one component, wherever it shows. While not in voice it also says where
// else people are talking (issue #596), with a way to open that channel: only
// to open it, since joining is always Join voice, here.
//
// Voice options has the choice of microphone (issue #658): System default or
// a device the browser lists, with the device the capture is on. A microphone
// that goes is said in the notes, and nothing is sent until one is chosen.
// It also has the switch for the browser's voice processing (issue #659),
// with what the capture says of it.
//
// It has the choice of speakers too (issue #660), where the browser lets a
// page choose: System default or an output the browser lists, the one in
// use selected. A choice the browser refuses, and speakers that went, are
// said in the notes.
//
// Before joining there is a private microphone test (issue #846): a level
// meter, and the person's own voice played back if they ask, with nothing
// sent. It is in Voice options, which also opens while not in voice (issue
// #3366), so the strip stays one row: where you are, Join voice, Watch only.
// Joining voice, or closing Voice options, ends it.
//
// And a volume and Mute for me for each other person in voice (issues #661,
// #3575), for the viewer alone and saved to their account (volumes.ts): under
// Voice options, and on a person's chip in the roster how loud they are played
// while it is not 100%, or "muted by you". What is not saved is said in the
// notes and beside the volumes.
//
// And the camera (ADR-015, design §7.1): a Camera button beside Mute and
// Share, offered to someone who holds use_camera on a grant that may
// publish, and never in Watch only or Listen only. There is no key for it.
// "Camera in use" and "Sending video" come from the person's own track
// alone (S5); others see "camera" on the person's chip. Voice options has
// the camera picker, under the microphone's, and a private camera test.
// "Show video (n)" opens the call view (CallView.tsx) while anyone in the
// room has a camera on, and it never opens by itself (O8). Its remembered
// "Hide non-video participants" choice can close it when no camera or watched
// share remains; a later camera offers Show video again, without opening it.
// Every live stream is a tile on the stage, with a live preview of its
// picture where one runs and Watch stream (voice-multi-share.md §7.1, §7.6,
// #1509, #2556): the people's tiles join them only with the person's choice to
// view, and a focused stream is the main picture with every other tile in the
// strip (design §7.4). Room presence marks live sharers in the roster and on
// both kinds of tiles (#2555).
import { useCallback, useContext, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent as KeyEvent, type MouseEvent as PressEvent, type ReactNode, type RefObject } from 'react';
import { createPortal } from 'react-dom';
import { readHideNonVideo, writeHideNonVideo } from '../api';
import { archivedLine } from '../archived';
import type { ChannelRef } from '../channelTarget';
import { useSidebarRoom, type SidebarRoom } from '../ChannelList';
import { Glyph, type IconName } from '../Icons';
import { Face } from '../pictures';
import { AgentVoiceMark } from '../Identity';
import type { ChannelV0 } from '../schema/channel';
import { MicTestShown, onPhoneCamera, RosterInList, useCoarsePointer, usePhone, useReportVoicePhase, useReportVoiceWatching, voicePhaseLabel, VoiceSheet, VoiceStrip, voiceStripLabel } from '../phone';
import { platform } from '../platform';
import { StageHost } from '../stage';
import { MicTest } from './MicTest';
import { cameraNote, cameraOffForYou, cameraOn, listenOnlyCamera, watchOnlyCamera } from './camera';
import { CallView, callTiles, type Tile } from './CallView';
import { CameraTest } from './CameraTest';
import { LiveBadge, sharingLabel } from './LiveBadge';
import type { Person } from '../useLiveChannel';
import { openAudio, type Departure, type Phase, type Processing, type VoiceState } from './connection';
import { clampTail, maxTail, releasePage, releaseStep } from './gate';
import { keyLabel, talkKeyForMouseButton } from './keys';
import { departureBound, useDepartedOccupancy, useVisibleOccupancy } from './departure';
import { hiddenMuteNote, hiddenMuteStripNote } from './phoneHide';
import { occupants, qualityLabel, serverMutedIn, serverMutes, sharers, type Occupant } from './presence';
import { endedNote, ownPageNote, reconnectingNote, resumedNote, resumingNote, sharedNote, shortShareNote, soundNote, type ShareFrameRate, type ShareResolution } from './share';
import { MuteForEveryone } from './MuteForEveryone';
import { channelNamed, mutedByModerator, mutedByModeratorShort, mutedByModeratorTitle, mutedLine, liftedLine, useReadMutes, useRoomMutes, useServerMute, type ServerMute } from './serverMute';
import { ShareQualityMenu, autoNote, cautionFor, estimateWords, resolutionWords, shareFrameRates, shareResolutionChoices } from './ShareQualityMenu';
import { SelfShareView, ShareCaptureWarning, ShareReadout, ShareView } from './ShareView';
import { previewed, previewMode, useDataSaver } from './previews';
import { StreamPreview } from './StreamPreview';
import { nobody, type InVoice } from './useOccupancy';
import { VoiceDiagnostics } from './VoiceDiagnostics';
import type { VoiceControl } from './useVoice';
import { ServerMuted, VoiceSilence, voiceSilence, type Silence } from './VoiceSilence';
import type { SetMuted, SetVolume } from './volumes';
import { mutedForYou, PersonVolume, volumeWords, VolumeList, type Other } from './PersonVolume';
import { microphoneCaptured, transmitLabel, VoiceStatus } from './VoiceStatus';

// The keys that hold Hold to talk down while it has focus.
function holdKey(e: KeyEvent): boolean {
  return e.key === ' ' || e.key === 'Enter';
}

// The icon controls keep their old names for assistive technology. The tooltip
// repeats the name and any shortcut for sighted pointer and keyboard users.
export function VoiceIconLabel({ label, shortcut }: { readonly label: string; readonly shortcut?: string }) {
  return (
    <>
      <span className="label">{label}</span>
      <VoiceTooltip label={label} {...(shortcut === undefined ? {} : { shortcut })} />
    </>
  );
}

// VoiceTooltip is the tooltip alone, for a control whose name is already
// drawn or read some other way (Hold to talk keeps its words and its key).
export function VoiceTooltip({ label, shortcut }: { readonly label: string; readonly shortcut?: string }) {
  return <span className="voice-tooltip" aria-hidden="true">{label}{shortcut === undefined ? '' : ` (${shortcut})`}</span>;
}

const talkFocusWarningKey = 'conch.web.voice.talk-focus-warning.v1';

// nameOf names someone in voice. The viewer is their own name (viewerName,
// from the signed-in identity), or "You" while that is not known; while this
// page is not the one in voice, "<name> (on another device)" (issue #591,
// F24): one person holds one place in a room, so that place is another page's.
export function nameOf(people: ReadonlyMap<number, Person>, id: number, viewer: number, elsewhere = false, viewerName = ''): string {
  if (id === viewer) {
    const own = viewerName === '' ? 'You' : viewerName;
    return elsewhere ? `${own} (on another device)` : own;
  }
  return people.get(id)?.name ?? `Member ${String(id)}`;
}

// Where else people are in voice (issue #596): the channel with the most,
// ties to the lower id, and how many other channels have someone. The channel
// on screen is not one of them: its people are the roster.
export interface Busiest {
  readonly name: string;
  readonly count: number;
  readonly more: number;
}

export function busiest(channels: readonly ChannelV0[], occupancy: InVoice, viewed: string | null): Busiest | null {
  let best: { readonly channel: ChannelV0; readonly count: number } | null = null;
  let found = 0;
  for (const channel of channels) {
    const count = occupancy.get(channel.id)?.count ?? 0;
    if (channel.name === viewed || count <= 0) continue;
    found++;
    if (best === null || count > best.count || (count === best.count && channel.id < best.channel.id)) best = { channel, count };
  }
  return best === null ? null : { name: best.channel.name, count: best.count, more: found - 1 };
}

// How long "<name> stopped sharing." stays (issue #591, F15).
export const stoppedFor = 5000;

// How long a moderator's mute, or its end, stays drawn over the phone's strip.
export const saidOverFor = 5000;

// A state beside a name in the roster: a pill on screen, " (speaking)" in the
// text read out.
// A glyph, where given, stands for the words in the phone Voice view's
// crowded chip (#2512): the words give way to it there, and are still read.
function Tag({ text, glyph }: { readonly text: string; readonly glyph?: IconName }) {
  if (glyph === undefined) {
    return (
      <span className="tag">
        <span className="vh"> (</span>
        {text}
        <span className="vh">)</span>
      </span>
    );
  }
  return (
    <span className={`tag tag-${glyph === 'speakerOff' ? 'speaker' : glyph}`}>
      <Glyph name={glyph} />
      <span className="vh"> (</span>
      {text}
      <span className="vh">)</span>
    </span>
  );
}

// Dot is a chip's sending or speaking mark: a dot on the corner of its avatar
// (the avatar's own box, so it stays there however the chip wraps), out of the
// chip's flow. In a narrow window, the mark at the avatar's edge is a
// waveform for speaking or a microphone for sending. In both layouts
// the chip is the same size with or without the mark. It used to be a pill
// after the name, and a pill wider than the room left wrapped the
// chip onto a second line and moved every control below it, Hold to talk under
// a held finger among them (issue #2211). The dot is for the eye; Said is the
// word read out, after the name as before. Flag is the word shown. The same
// mark drives the phone's roster highlight, including while presence reports
// sending before LiveKit reports speech (issue #2660).
function Dot({ text }: { readonly text: 'sending' | 'speaking' }) {
  return <span className={`state ${text}`} aria-hidden="true"><Glyph name={text === 'speaking' ? 'wave' : 'mic'} /></span>;
}

function Said({ text }: { readonly text: 'sending' | 'speaking' | undefined }) {
  return text === undefined ? null : <span className="vh said"> ({text})</span>;
}

// Flag is another person's speaking, mute or deafen as a word on their chip
// (#2692, UI-talk-4 and UI-talk-6): text, not the ring's colour alone. It is
// in the chip's flow, on a line under the name that every remote chip holds,
// the name and the line together no taller than the avatar, and the name's
// column at least the longest word wide, so the chip is the same size with
// any word or none and nothing else in it is covered or moved. One
// per chip: mute or deafen before speaking, as on the badge it replaces;
// speech the poller still reports beside a mute shows in the ring. A mute or
// deafen flag is the image, named as the badge was; the speaking flag is for
// the eye, since Said reads out the word. Where a capped roster has no room
// for words the slot is hidden, the word is still read out, and the badge
// beside the avatar shows mute and deafen.
// A moderator's mute (issue #3609) takes the slot before any other word: "mod
// mute", never "muted" alone, which is their own mute, nor "muted by you".
function Flag({ text, own = false }: { readonly text: Silence | 'speaking' | 'moderated' | undefined; readonly own?: boolean }) {
  let flag = null;
  // The viewer's own chip leads with "you" and says "talking" for speech. A
  // quiet viewer's line is empty, as any quiet chip's is, so the names stay level.
  if (text === 'speaking') flag = <span className="tag flag speaking" aria-hidden="true">{own ? 'you · talking' : 'speaking'}</span>;
  else if (text === 'moderated') {
    flag = own
      ? <span className="tag flag muted" aria-hidden="true">{`you · ${mutedByModeratorShort}`}</span>
      : <span className="tag flag muted" role="img" aria-label={mutedByModeratorTitle} title={mutedByModeratorTitle}>{mutedByModeratorShort}</span>;
  } else if (text !== undefined) {
    const label = text === 'deafened' ? 'Deafened' : 'Muted';
    // The viewer's badge beside the avatar is the named image, so their word is for the eye.
    flag = own
      ? <span className={`tag flag ${text}`} aria-hidden="true">{`you · ${text}`}</span>
      : <span className={`tag flag ${text}`} role="img" aria-label={label} title={label}>{text}</span>;
  }
  return <span className="flag-slot">{flag}</span>;
}

export function VoicePanel({
  voice: given,
  viewer,
  viewerName = '',
  people,
  viewed,
  channels = [],
  occupancy = nobody,
  cameraAllowed = false,
  archived = false,
  onOpen,
}: {
  readonly voice: VoiceControl;
  readonly viewer: number;
  // The viewer's own name, from the signed-in identity; empty while unknown,
  // when the viewer is "You".
  readonly viewerName?: string;
  readonly people: ReadonlyMap<number, Person>;
  readonly viewed: string | null;
  // The viewer's channels, and how many are in each one's voice: for the line
  // that says where else people are talking.
  readonly channels?: readonly ChannelV0[];
  readonly occupancy?: InVoice;
  // The channel on screen is archived (issue #844): it has no voice. Someone
  // in voice there is ended by the server, and the strip follows.
  readonly archived?: boolean;
  // Whether whoami says the viewer may turn a camera on (use_camera). The
  // server decides each claim; this only offers the button.
  readonly cameraAllowed?: boolean;
  // Opens a channel, as the channel list does: the way back to the one voice
  // is in, from any other.
  readonly onOpen: (name: string) => void;
}) {
  const { snapshot, client, setVolume, setMuted } = given;
  const presence = snapshot.kind === 'presence' ? snapshot.presence : null;
  // Whether presence lists the viewer: in voice on some page, this one or
  // another. Presence lags a Leave voice by up to a poller pass, and until it
  // catches up the viewer listed may be this page's old place, not another
  // device's (issue #591). Only a Leave lingers so: a page stopped because
  // another device took over is not in that room any more.
  const reportedRoster = useMemo(() => occupants(presence), [presence]);
  const own = reportedRoster.find((o) => o.principal === viewer);
  // A moderator's mute of the viewer (issue #3609), in the room this page is
  // in. It takes the microphone and nothing else, so while it lasts the
  // controls are those of somebody who may talk: Camera and Share screen stay,
  // and nothing in the section moves as it comes and goes. The state's words
  // say what is true (VoiceStatus, TalkControl).
  const joinedId = channels.find((channel) => channel.name === given.state.channel)?.id;
  const ownRoom = given.state.phase === 'idle' || given.state.phase === 'stopped' || given.state.viewer || given.state.companion ? null : given.state.channel;
  const serverMute = useServerMute({
    room: ownRoom,
    muted: joinedId === undefined || presence?.channel_id === joinedId ? serverMutedIn(presence, viewer) : null,
    closed: given.state.phase === 'connected' ? given.state.listenOnly : null,
    talking: given.state.talking || given.state.transmitting,
  });
  const serverMuted = serverMute.says === 'muted';
  useEffect(() => { client.setServerMuted(serverMuted); }, [client, serverMuted]);
  // The phone's strip has no state line: what a moderator did is drawn over it
  // for a moment, and the mute again on a press of Hold to talk.
  const [saidOver, setSaidOver] = useState<string | null>(null);
  const sayAgain = useCallback(() => { setSaidOver(mutedLine); }, []);
  useEffect(() => { setSaidOver(serverMute.says === 'muted' ? mutedLine : serverMute.says === 'lifted' ? liftedLine : null); }, [serverMute.says]);
  useEffect(() => {
    if (saidOver === null) return;
    const timer = window.setTimeout(() => { setSaidOver(null); }, saidOverFor);
    return () => { window.clearTimeout(timer); };
  }, [saidOver]);
  const micAway = given.state.listenOnly && (serverMuted || serverMute.hold);
  const voice = useMemo((): VoiceControl => (micAway ? { ...given, state: { ...given.state, listenOnly: false } } : given), [given, micAway]);
  const { state } = voice;
  const stage = useContext(StageHost);
  const [hideNonVideo, setHideNonVideo] = useState(readHideNonVideo);
  const [focusShow, setFocusShow] = useState(false);
  const showVideoButton = useRef<HTMLButtonElement>(null);
  // Each publisher's volume survives its tile moving or being watched again;
  // one stream's control never changes another's (voice-multi-share.md §7.1).
  const shareVolumes = useRef(new Map<number, number>());
  // More about sharing opens Voice options at the full share notes, and
  // takes focus there once they are shown (issue #600).
  const about = useRef<HTMLElement>(null);
  const [toAbout, setToAbout] = useState(false);
  const browser = platform.name === 'browser';
  const [talkFocusWarningDismissed, setTalkFocusWarningDismissed] = useState(
    () => browser && platform.credentials.readPreference(talkFocusWarningKey) === 'dismissed',
  );
  const talkButton = useRef<HTMLButtonElement>(null);
  // A touch screen has no talk key to explain (F18).
  const coarse = useCoarsePointer();
  const inVoice = state.phase !== 'idle' && state.phase !== 'stopped';
  const watchingShare = browser && state.watched.size > 0;
  // About talking and sharing starts closed on every join: leaving unmounts Voice options.
  // The open microphone has no level meter to hear with, while a connection
  // holds the microphone (as VoiceStatus's captured): said in the notes, and
  // in the phone's strip, where the notes are hidden.
  const noMeter =
    (state.phase === 'connected' || state.phase === 'reconnecting') && state.mode === 'open' && !state.meter && !given.state.listenOnly && !state.watchOnly && !state.missing;
  // The browser holds playback back until a tap (iOS Safari): said by a
  // button, in the notes and in the phone's strip, which hides them.
  const noPlayback = (state.phase === 'connected' || state.phase === 'reconnecting') && !state.playback && !state.companion;
  // The phone layout's Voice button and strip follow it (issue #929).
  useReportVoicePhase(state.phase);
  useReportVoiceWatching(state.watched.size > 0);
  const micTestShown = useContext(MicTestShown);
  // On a phone under Chat and Channels, in voice, the section is the strip of
  // controls (issue #1028). The strip's state button opens the Voice view,
  // where the roster is shown. The notes and Voice options stay mounted,
  // hidden, and the watched share stays on the stage.
  const toVoiceView = useContext(VoiceStrip);
  const stripOpens = inVoice ? toVoiceView : null;
  const strip = stripOpens !== null;
  const narrow = usePhone();
  useEffect(() => {
    client.showVideo(!strip);
  }, [client, strip]);
  // Leave voice takes itself away once the client has drained (up to a
  // second): if it had focus then, focus goes to Join voice rather than to
  // the page's top (issue #590).
  const left = useRef(false);
  const joinButton = useRef<HTMLButtonElement>(null);
  const listed = own !== undefined;
  const [wasIn, setWasIn] = useState(inVoice);
  const [lingers, setLingers] = useState(false);
  if (wasIn !== inVoice) {
    setWasIn(inVoice);
    setLingers(!inVoice && state.phase === 'idle');
  } else if (lingers && !listed) {
    setLingers(false);
  }
  // The connection this page left, by Leave voice (issue #2681): while the
  // channel's presence on screen still shows that listing, or one from before
  // it, it is this page's old place, left out of the roster. The client names
  // one only when this page was the person's one connection, so nothing live
  // is dropped.
  // The channel list can still show the old occupancy after presence drops
  // the listing. Correct that document until occupancy updates or presence
  // lists a new connection. Both corrections expire departureBound after the
  // leave (issue #2762). The timer ends them; a hidden page's timers run late,
  // so the time is also checked as each document comes, before it is painted,
  // and as the page is shown again. A clock set back stops only the checks.
  const departure = inVoice ? null : state.departed;
  const [departing, setDeparting] = useState<{ readonly departure: Departure; readonly occupancy: InVoice; readonly expired: boolean } | null>(null);
  if (departure !== (departing?.departure ?? null)) setDeparting(departure === null ? null : { departure, occupancy, expired: false });
  const expire = useCallback(() => {
    setDeparting((current) => current === departing && current !== null ? { ...current, expired: true } : current);
  }, [departing]);
  const expireIfDue = useCallback(() => {
    if (departing !== null && !departing.expired && Date.now() >= departing.departure.leftAt + departureBound) expire();
  }, [departing, expire]);
  useEffect(() => {
    if (departing === null || departing.expired) return;
    const remaining = departing.departure.leftAt + departureBound - Date.now();
    const timer = window.setTimeout(expire, Math.min(remaining, departureBound));
    document.addEventListener('visibilitychange', expireIfDue);
    return () => {
      window.clearTimeout(timer);
      document.removeEventListener('visibilitychange', expireIfDue);
    };
  }, [departing, expire, expireIfDue]);
  useLayoutEffect(expireIfDue, [expireIfDue, presence, occupancy]);
  const live = departing !== null && !departing.expired && departing.departure === departure;
  const departedRoom = live && presence?.available === true && presence.channel_id === departing.departure.channel;
  const ownLeft = departedRoom && own !== undefined && Date.parse(own.joinedAt) <= Date.parse(departing.departure.joinedAt);
  useDepartedOccupancy(departedRoom && (ownLeft || !listed) ? departing.departure.channel : null, viewer, departing?.occupancy ?? occupancy);
  const elsewhere = !inVoice && listed && !ownLeft && (departure !== null || state.besideOnLeave || !lingers);
  // The viewer's own chip, tile and row say what their state line says, not
  // presence a moment behind it.
  const ownMuteSaid = ownRoom !== null && serverMute.says !== null;
  const shownRoster = useMemo(() => (
    ownLeft ? reportedRoster.filter((o) => o.principal !== viewer)
      : ownMuteSaid ? reportedRoster.map((o) => (o.principal === viewer && (o.serverMuted === true) !== serverMuted ? { ...o, serverMuted } : o))
        : reportedRoster
  ), [ownLeft, reportedRoster, viewer, ownMuteSaid, serverMuted]);
  // Every live share gets a tile; anyone else's may be watched on demand
  // (voice-multi-share.md §7.1, issue #1509).
  const streams = sharers(presence);
  const theirStreams = streams.filter((s) => s.principal !== viewer);
  // Which unwatched streams show a live preview on their tile (issue #2556,
  // voice-multi-share.md §7.6): the first maxPreviews in the streams' order,
  // moving on a wide window, a slow still on a phone, none under the
  // browser's data saver or for a publisher without a preview layer. A phone
  // watching a stream previews nothing, whether or not it is on the stage
  // (Back to grid ends the focus, not the watch): the switcher is the way to
  // another.
  const saveData = useDataSaver();
  const previewing = previewed(streams.map((s) => s.principal), state.watched, viewer, previewMode(narrow, saveData || (narrow && state.watched.size > 0)), state.previewUnavailable);
  // Watched shares that ended (issue #591, F15): their names by publisher, the
  // previous watch set, and the note that a stream stopped, said for stoppedFor.
  const watchedNames = useRef(new Map<number, string>());
  const wasWatching = useRef<ReadonlySet<number>>(new Set());
  const [stopped, setStopped] = useState<{ readonly principal: number; readonly name: string } | null>(null);

  useEffect(() => {
    if (!voice.capturing) return;
    // Capture phase on the window, and no further: the key being chosen is
    // not also a page shortcut (F6, Ctrl+/, Ctrl+K; issue #2721), as in the
    // desktop app's TalkKeySetup.
    const onKey = (e: KeyboardEvent) => {
      e.preventDefault();
      e.stopPropagation();
      if (e.code === 'Escape') voice.capture(false);
      else voice.setTalkKey(e.code);
    };
    const onMouse = (e: MouseEvent) => {
      const key = talkKeyForMouseButton(e.button);
      if (key === null) return;
      e.preventDefault();
      e.stopPropagation();
      voice.setTalkKey(key);
    };
    window.addEventListener('keydown', onKey, true);
    window.addEventListener('mousedown', onMouse);
    return () => {
      window.removeEventListener('keydown', onKey, true);
      window.removeEventListener('mousedown', onMouse);
    };
  }, [voice]);

  // Only on a live snapshot that says voice is up: not while loading, while
  // the server cannot be reached, or after the socket was closed for good.
  const viewedChannel = channels.find((channel) => channel.name === viewed);
  const canJoin = voice.secure && presence !== null && presence.available && (viewedChannel === undefined || presence.channel_id === viewedChannel.id);
  // While not in voice, Voice options holds the private microphone test,
  // offered only when Join is (a live connection, voice up) and where the
  // layout shows the test (P3-09; issue #3366).
  const micTestOffered = !inVoice && canJoin && micTestShown;
  const { options, setOptions, covered, button: optionButton, panel, onClose, onShrink, sheet, onSheet } = useOptionsDisclosure({
    hidden: strip || (!inVoice && !micTestOffered),
    capturing: voice.capturing,
    toAbout,
  });

  // Voice options starts closed on every join and every leave: the idle panel
  // (the microphone test) and the in-voice panel are different contents.
  useEffect(() => {
    setOptions(false);
  }, [inVoice, setOptions]);

  // And it closes when the microphone test stops being offered while it is
  // open (voice went down, the connection dropped), so it does not reopen by
  // itself when Join comes back.
  useEffect(() => {
    if (!inVoice && !micTestOffered) setOptions(false);
  }, [inVoice, micTestOffered, setOptions]);

  // The talk key capture ends with the panel it was started in, by whatever
  // route the panel closes (outside press, its button, the phone's strip, or
  // leaving voice): otherwise the next key anywhere would set the talk key.
  const shown = options && !strip && inVoice;
  const capturing = voice.capturing;
  const wasShown = useRef(shown);
  useEffect(() => {
    if (wasShown.current && !shown && capturing) voice.capture(false);
    wasShown.current = shown;
  }, [shown, capturing, voice]);

  useEffect(() => {
    if (!toAbout || !options) return;
    setToAbout(false);
    about.current?.focus();
  }, [toAbout, options]);

  useEffect(() => {
    if (state.phase !== 'idle' || !left.current) return;
    left.current = false;
    if (document.activeElement === null || document.activeElement === document.body) joinButton.current?.focus();
  }, [state.phase]);

  // A watch ends without a note when its stream is still live (Stop watching),
  // when this page leaves voice, or while a renewed room is still being waited
  // for. A watched stream that disappears while this page remains in voice has
  // ended: say whose it was while its sharer is still in voice. The notice
  // clears when they leave. Other streams' state does not affect that decision
  // (issue #591, F15; voice-multi-share.md §7.1, #1509; issue #2681).
  const liveStreams = new Set(streams.map((s) => s.principal));
  const sharerStillInVoice = stopped !== null && reportedRoster.some((o) => o.principal === stopped.principal);
  // Watches the client still holds while their streams are gone from
  // presence: the room is being renewed (heldTiles below).
  const held = [...state.watched].filter((principal) => principal !== viewer && !liveStreams.has(principal));
  useEffect(() => {
    for (const principal of state.watched) {
      if (liveStreams.has(principal)) watchedNames.current.set(principal, nameOf(people, principal, viewer));
    }
    for (const principal of wasWatching.current) {
      if (state.watched.has(principal) || liveStreams.has(principal) || !inVoice) continue;
      const name = watchedNames.current.get(principal);
      if (name !== undefined && reportedRoster.some((o) => o.principal === principal)) setStopped({ principal, name });
      watchedNames.current.delete(principal);
    }
    wasWatching.current = new Set(state.watched);
  }, [state.watched, liveStreams, inVoice, people, viewer, reportedRoster]);

  // A phone plays one stream at a time, focused (voice-multi-share.md §7.1).
  // A page that becomes narrow while it watches several (a window made
  // narrower, a tablet turned) keeps the focused one, or else the first
  // watched in the streams' order, focuses it and lets the others go. Once
  // narrow, a second watch is the switcher's, which ends the first; Back to
  // grid leaves the one stream watched and unfocused, as chosen.
  const wasNarrow = useRef(narrow);
  const streamOrder = streams.map((s) => s.principal).join(',');
  useEffect(() => {
    const entered = narrow && !wasNarrow.current;
    wasNarrow.current = narrow;
    if (!narrow || state.watched.size === 0) return;
    if (!entered && state.watched.size === 1) return;
    const order = streamOrder === '' ? [] : streamOrder.split(',').map(Number);
    const focused = state.focusedShare;
    const keep = focused !== null && state.watched.has(focused) ? focused : (order.find((p) => state.watched.has(p)) ?? [...state.watched][0]);
    if (keep === undefined || (state.watched.size === 1 && focused === keep)) return;
    client.switchStream(keep);
  }, [client, narrow, state.watched, state.focusedShare, streamOrder]);

  useEffect(() => {
    if (stopped === null) return;
    if (!inVoice || !sharerStillInVoice) {
      setStopped((current) => current === stopped ? null : current);
      return;
    }
    const timer = window.setTimeout(() => {
      setStopped(null);
    }, stoppedFor);
    return () => {
      window.clearTimeout(timer);
    };
  }, [stopped, inVoice, sharerStillInVoice]);

  // The roster is the joined channel's when in voice, else the one on screen:
  // its moderation action, question, request and standing all follow it.
  const rosterChannel = (inVoice ? state.channel : null) ?? viewed;
  const mayModerateRoster = useMayModerateIn(rosterChannel, viewed, channels);
  const liftsOwn = useLiftsOwnMute();
  // The channel list's rows for the roster's room say what its chips do
  // (issue #3365), and are who is in voice where the list is beside this
  // section (RosterInList), which then has no roster of its own: speaking or
  // sending, mute or deafen, someone else's camera, volumes and, for a
  // moderator, Remove from voice. They reflect the media room even when the
  // viewer browses another channel or hides the roster by switching to Chat
  // or Channels on a phone. The room is registered for as long as this page
  // shows it; nobody is said to speak while the room's presence is not live,
  // as through a reconnect, and someone muted or deafened is said to be that
  // (#2692).
  const inList = useContext(RosterInList);
  const ownSilence = (inVoice || lingers) && !state.viewer ? voiceSilence(state) ?? null : undefined;
  const speechChannel = inVoice ? channels.find((channel) => channel.name === state.channel)?.id ?? null : null;
  const speechLive = state.phase === 'connected' && presence?.available === true && presence.channel_id === speechChannel;
  const rosterId = channels.find((channel) => channel.name === rosterChannel)?.id ?? null;
  const roomLive = presence?.available === true && presence.channel_id === rosterId;
  // Who may mute here is offered it once the server's list was read, and
  // presence keeps that list current for whoever is in voice (serverMute.ts).
  useReadMutes(channelNamed(rosterChannel, rosterId), mayModerateRoster);
  useRoomMutes(roomLive ? rosterId : null, useMemo(() => serverMutes(presence), [presence]));
  const listRoom = useMemo((): SidebarRoom | null => {
    if (rosterId === null) return null;
    const marks = new Map<number, 'speaking' | 'sending'>();
    const silences = new Map<number, Silence>();
    const cameras = new Set<number>();
    const moderated = new Set<number>();
    if (roomLive) {
      for (const person of shownRoster) {
        if (person.serverMuted === true) moderated.add(person.principal);
        const { silence, mark } = occupantState(person, viewer, elsewhere, ownSilence, speechLive ? state.speaking : noSpeakers);
        if (silence !== undefined) silences.set(person.principal, silence);
        else if (mark !== undefined) marks.set(person.principal, mark);
        if (person.camera && person.principal !== viewer) cameras.add(person.principal);
      }
    }
    return {
      channel: rosterId,
      viewer,
      marks,
      silences,
      serverMuted: moderated,
      cameras,
      elsewhere,
      volumes: inVoice ? state.volumes : noVolumes,
      onVolume: inVoice ? setVolume : null,
      onMute: inVoice ? setMuted : null,
      moderate: mayModerateRoster && rosterChannel !== null ? rosterChannel : null,
      liftsOwn,
    };
  }, [rosterId, roomLive, shownRoster, viewer, elsewhere, ownSilence, speechLive, state.speaking, inVoice, state.volumes, setVolume, setMuted, mayModerateRoster, rosterChannel, liftsOwn]);
  useSidebarRoom(listRoom);

  // Where else people are talking, while this page is not in voice: in voice,
  // the strip describes the viewer's own connection.
  const visibleOccupancy = useVisibleOccupancy(occupancy, viewer);
  const away = inVoice ? null : busiest(channels, visibleOccupancy, viewed);
  const awayLine = away === null ? null : <Elsewhere where={away} onOpen={onOpen} />;

  const videoRoster = inVoice && presence !== null && !presence.available ? [] : shownRoster;
  const visibleCameraCount = videoRoster.filter((o) => o.principal !== viewer && o.camera).length + (state.cameraTrack === 'published' ? 1 : 0);
  const emptyCall =
    inVoice &&
    state.viewing &&
    !strip &&
    hideNonVideo &&
    streams.length === 0 &&
    held.length === 0 &&
    state.cameraTrack === 'none' &&
    !videoRoster.some((o) => o.principal !== viewer && o.camera);
  useEffect(() => {
    if (!emptyCall) return;
    setFocusShow(true);
    client.viewVideo(false);
  }, [client, emptyCall]);
  useEffect(() => {
    if (!focusShow || visibleCameraCount === 0) return;
    const at = document.activeElement;
    if (at === null || at === document.body) showVideoButton.current?.focus();
    setFocusShow(false);
  }, [focusShow, visibleCameraCount]);

  if (viewed === null && !inVoice) {
    // No channel to show (it was lost, or none is open). A stopped client
    // still says why it stopped.
    return (
      <section aria-label="Voice" className="voice">
        <div className="voice-state">
          <p className="voice-phase">{voicePhaseLabel[state.phase]}</p>
          {awayLine}
          {state.why === null ? null : <p role="status" className="hint">{state.why}</p>}
        </div>
      </section>
    );
  }
  if (!inVoice && archived) {
    return (
      <section aria-label="Voice" className="voice">
        <div className="voice-state">
          <p className="voice-phase">Not in voice</p>
          <p className="hint">Voice is off. {archivedLine}</p>
          {awayLine}
        </div>
      </section>
    );
  }
  if (!inVoice && presence !== null && !presence.configured) {
    return (
      <section aria-label="Voice" className="voice">
        <div className="voice-state">
          <p className="voice-phase">Not in voice</p>
          <p className="hint">Voice is not set up on this server</p>
        </div>
      </section>
    );
  }
  if (!inVoice && snapshot.kind === 'not_allowed') {
    // Nothing to join: the person's access has no voice. A stopped client
    // still says why it stopped.
    return (
      <section aria-label="Voice" className="voice">
        <div className="voice-state">
          <p className="voice-phase">Not in voice</p>
          <p className="hint">Your account does not include voice. Ask whoever invited you.</p>
          {state.why === null ? null : <p role="status" className="hint">{state.why}</p>}
        </div>
      </section>
    );
  }

  // Joined while the server reports voice down (the signalling cut while
  // media runs on, issue #644): presence has nothing true to list, so the
  // roster goes and the strip says so.
  const cutOff = inVoice && presence !== null && !presence.available;
  const roster = cutOff ? [] : [...shownRoster].sort((a, b) => a.principal - b.principal);
  const speaking = state.speaking;
  const ownSilenced = state.muted || state.deafened;
  const silenced = ownSilenced || serverMuted;
  // One tile per live stream, beside the camera tiles. An unwatched tile shows
  // a live preview where the plan gives it one, and offers Watch stream, which
  // watches the stream and puts it on the stage (issue #2556); a watched one
  // owns its player, volume and focus control, and is marked as watched. The
  // viewer's own tile offers Stop sharing (voice-multi-share.md §7.1, #1509).
  // Each compact tile shows the LIVE badge in place of its full title; a
  // phone without a switcher needs the watched publisher's name here too.
  // How many tiles the stage holds, known once the people's tiles are
  // (below): a stream watched while it has company is put on the stage,
  // focused; alone, it already fills the call view (issue #2556).
  let stageTiles = 0;
  const streamTiles: Tile[] = streams.map((stream) => {
    const me = stream.principal === viewer;
    const name = me ? 'You' : nameOf(people, stream.principal, viewer);
    const quality = qualityLabel(stream.quality);
    const watched = state.watched.has(stream.principal);
    return {
      principal: stream.principal,
      name,
      me,
      camera: false,
      kind: 'share',
      principalKind: people.get(stream.principal)?.kind ?? null,
      watched,
      startedAt: stream.startedAt,
      render: (focus, compact, onToggleLayout, showCompactPublisher) => {
        if (me) return <SelfShareView client={client} quality={quality} compact={compact} />;
        if (!watched) return (
          <StreamPreview
            client={client}
            principal={stream.principal}
            name={name}
            kind={people.get(stream.principal)?.kind ?? null}
            quality={quality}
            preview={previewing.has(stream.principal)}
            still={narrow}
            picture={state.previewPictures.has(stream.principal)}
            disabled={state.phase !== 'connected'}
            compact={compact}
            onWatch={() => {
              // A phone plays one stream at a time, focused: Watch there is
              // the switcher's step (voice-multi-share.md §7.1). Elsewhere
              // the stream is watched, beside any other stream already
              // watched, and with other tiles on the stage it is put on the
              // stage, focused, the others in the strip (issue #2556).
              if (narrow) client.switchStream(stream.principal);
              else {
                client.watchStream(stream.principal, true);
                if (stageTiles > 1) client.focusShare(stream.principal);
              }
            }}
          />
        );
        return <ShareView client={client} state={state} principal={stream.principal} name={name} kind={people.get(stream.principal)?.kind ?? null} audio={stream.sharingAudio} volume={shareVolumes.current.get(stream.principal) ?? 1} onVolumeChange={(volume) => { shareVolumes.current.set(stream.principal, volume); }} onFocus={focus} compact={compact} showCompactPublisher={showCompactPublisher} onToggleLayout={onToggleLayout} watching />;
      },
    };
  });
  // A watch the client still holds while its stream is gone from presence:
  // the room is being renewed, and the client waits for the same publisher's
  // stream (connection.ts awaitShare, holdEnding; #1509, #1930). Its tile, and
  // the video element in it, stay as they were, saying it is reconnecting:
  // the next room plays the stream into that same element, so a picture
  // popped out stays popped out, which the browser lets a page do again only
  // from a tap (#1839). The tile goes when the watch does: the wait running
  // out, or Stop watching.
  const heldTiles: Tile[] = held.map((principal) => {
    const name = nameOf(people, principal, viewer);
    return {
      principal,
      name,
      me: false,
      camera: false,
      kind: 'share',
      principalKind: people.get(principal)?.kind ?? null,
      watched: true,
      render: (focus, compact, onToggleLayout, showCompactPublisher) => (
        <ShareView client={client} state={state} principal={principal} name={name} kind={people.get(principal)?.kind ?? null} audio={false} reconnecting volume={shareVolumes.current.get(principal) ?? 1} onVolumeChange={(volume) => { shareVolumes.current.set(principal, volume); }} onFocus={focus} compact={compact} showCompactPublisher={showCompactPublisher} onToggleLayout={onToggleLayout} />
      ),
    };
  });
  streamTiles.push(...heldTiles);
  // The call view is open while the person asked for video or live streams
  // offer tiles. Camera and stream tiles share one layout on the stage: the
  // focused stream is the main picture and the other tiles are the strip. The
  // people's tiles come only with the person's own choice to view (O8): live
  // streams alone open it with their tiles and nothing else, so no camera tile
  // waits for a camera that is not received. It stays the one CallView whether
  // open or closed, so no watched player is drawn again by opening or closing
  // it (design §7.4; multi-share §7.1, #1509). A watch held through a renewal
  // keeps it as its live stream did (heldTiles).
  const callOpen = inVoice && (state.viewing || streamTiles.length > 0) && !strip;
  const call = callOpen && state.viewing ? callTiles(roster, viewer, state.cameraTrack !== 'none', (id) => nameOf(people, id, viewer), viewerName, hideNonVideo, streamTiles.length) : null;
  const cameraTiles = call?.tiles.map((t) => ({ ...t, principalKind: people.get(t.principal)?.kind ?? null })) ?? [];
  stageTiles = streamTiles.length + (call?.tiles.length ?? 0);
  // In the phone layout under Chat and Channels (the strip) the stage holds a
  // focused watched share only: no call view and no camera tile, and no camera
  // received (showVideo). The person's choice to view is kept, so the view and
  // cameras are back with the Voice view, with no tap (O8).
  const staged = !inVoice || (strip && state.watched.size === 0) ? null : (
    <CallView
      client={client}
      state={state}
      serverMute={serverMute.says}
      viewer={viewer}
      tiles={[...cameraTiles, ...streamTiles]}
      liveStreams={liveStreams}
      hidden={call?.hidden ?? 0}
      open={callOpen}
      viewed={viewed}
      onOpen={onOpen}
      nameOf={(principal) => nameOf(people, principal, viewer, false, viewerName)}
      onMute={setMuted}
      hideNonVideo={hideNonVideo}
      onHideNonVideo={() => {
        const next = !hideNonVideo;
        setHideNonVideo(next);
        writeHideNonVideo(next);
      }}
      keepSaid={focusShow}
    />
  );
  // "<name> stopped sharing." is shown where the stage was, for stoppedFor
  // (issue #2198, UI-stream-5), not as small text after the help line. It is
  // transient: no space is kept for it, and the controls below move back up
  // when it goes, whether its time ran out or its sharer left voice first
  // (issue #2681). Both end in the same layout.
  const stoppedNotice = stopped === null || !inVoice || !sharerStillInVoice ? null : <p role="status" className="stage-notice">{stopped.name} stopped sharing.</p>;
  // One fragment either way, so the call view keeps its place (and its
  // state) when the notice comes and goes.
  // Where there is no stage content (a phone under Chat once its last share
  // ends), the notice alone would make the stage non-empty and the share
  // layout would clip the conversation's header: it is the strip's then.
  const onStage = staged === null ? null : <>{stoppedNotice}{staged}</>;
  // How many cameras are on in the room: everyone else's claims, and the
  // person's own while their track is published.
  const cameraCount = roster.filter((o) => o.principal !== viewer && o.camera).length + (state.cameraTrack === 'published' ? 1 : 0);
  // The Camera button is offered to someone who may publish with a camera:
  // not in Watch only, not on a grant that cannot publish (O14).
  // A camera that is on keeps its button, whatever whoami says by now, so it
  // can always be turned off.
  const canCamera = (cameraAllowed && !state.listenOnly && !state.watchOnly) || cameraOn(state.camera);
  // Where voice is (UX-09): a button back to that channel while another is on
  // screen, plain text while it is the one on screen.
  const joined = inVoice ? state.channel : null;
  const where =
    joined === null ? null : joined === viewed ? (
      ` · #${joined}`
    ) : (
      <>
        {' · '}
        <button type="button" className="voice-where" onClick={() => { onOpen(joined); }}>
          #{joined}
        </button>
      </>
    );
  // Where Join voice and Watch only go: the channel on screen. On a phone the
  // name is only read out, and the buttons show their verbs. With no channel
  // on screen there is nowhere to name.
  const dest = viewed === null ? null : <span className="dest">in #{viewed}</span>;
  // Share screen stays available while other people share; only the six-stream
  // cap can refuse a new claim now (voice-multi-share.md §5.1, #1509).
  // The full sharing notes are in Voice options (#600).
  const { features } = voice;
  // A viewer is listen only from the first frame. Use the join's viewer flag
  // for the row's status and help before the grant confirms it (#2210).
  const listenOnly = state.viewer || state.listenOnly;
  // A phone page hidden muted the open microphone (issue #2877). Without a
  // microphone (a later rejoin to listen or watch) Unmute to talk is wrong.
  const hiddenMuted = state.mutedOnHide && !listenOnly && !state.watchOnly;
  const shareLine = !listenOnly && features.canShare && state.share.kind === 'idle';
  const sharable = shareLine;
  // What About talking shows in Voice options: the talk-key line and the
  // sharing line. The focus warning still follows whether a talk key applies.
  const talkLine = state.mode === 'ptt' && !listenOnly && !state.watchOnly && !coarse;
  // Everyone else in the room joined, whose volumes Voice options sets.
  const others = roster.filter((o) => o.principal !== viewer).map((o) => ({ principal: o.principal, name: nameOf(people, o.principal, viewer), sharing: liveStreams.has(o.principal) }));
  const more = () => {
    setOptions(true);
    setToAbout(true);
  };
  const leave = (focused: boolean) => {
    left.current = focused;
    voice.leave();
  };

  // The browser's talk-key warning (issue #2691), until dismissed: above the
  // controls in the phone's strip, under them in a narrow window's Voice view,
  // where it would move them as it comes and goes (#2846), and beside the
  // state line elsewhere.
  const focusWarning = browser && inVoice && talkLine && !talkFocusWarningDismissed ? (
    <p className="hint talk-focus-warning">
      <span>Focus this tab to use the talk key.</span>
      {/* A close glyph, not the word: beside the state line in a 1440 px
          window the warning has about 260 px, and with the word it took two
          lines. */}
      <button type="button" className="quiet" aria-label="Dismiss talk key warning" title="Dismiss" onClick={(event) => {
        if (document.activeElement === event.currentTarget) talkButton.current?.focus();
        setTalkFocusWarningDismissed(true);
        platform.credentials.writePreference(talkFocusWarningKey, 'dismissed');
      }}>
        <Glyph name="close" />
      </button>
    </p>
  ) : null;

  return (
    <section aria-label="Voice" className={`voice phase-${state.phase}${state.transmitting && !silenced && !state.lineDown ? ' sending' : ''}${strip ? ' strip' : ''}`}>
      {/* Who is in voice on top, and below it where you are and the controls
          (issue #587); where the channel list is beside the section, who is
          in voice is its rows under the channel, and here only how many
          (issue #3365). The browser's talk-key warning, until dismissed, sits
          beside the state line, or above the controls in the phone's strip
          (issue #2691), or under them in a narrow Voice view (#2846). The dock sits on the window's bottom edge, so a
          roster that grows, or a longer status, moves the strip's top and
          leaves the controls where they were. The phone's strip keeps its
          controls in one row (issue #1028). */}
      <div className="voice-bar" inert={covered}>
        {strip || inList ? null : (
          <Roster channel={rosterChannel ?? undefined} channelId={rosterId} mayModerate={mayModerateRoster} reserve={inVoice} scrollable={narrow && inVoice && watchingShare} roster={roster} people={people} viewer={viewer} viewerName={viewerName} elsewhere={elsewhere} ownSilence={ownSilence} speaking={speaking} liveStreams={liveStreams} volumes={inVoice ? state.volumes : noVolumes} onVolume={inVoice ? setVolume : undefined} onMute={inVoice ? setMuted : undefined} />
        )}
        {awayLine}
        {strip ? focusWarning : null}
        <div className="voice-row">
          {stripOpens !== null ? (
            <StripState phase={state.phase} channel={state.channel} camera={state.cameraTrack !== 'none'} sending={talkSending(state, silenced)} muted={serverMuted} onOpen={stripOpens} />
          ) : (
            <div className="voice-state" tabIndex={inVoice ? 0 : undefined}>
              {/* The talk-key warning is on the state's own line, beside it
                  where there is room, so that it costs the dock no line of its
                  own (issue #2691: a 900 px window watching a share under the
                  desktop app's strip had no room for one). */}
              <div className="voice-phase-line">
                <p className="voice-phase">
                  {voicePhaseLabel[state.phase]}
                  {where}
                </p>
                {inList && inVoice && roster.length > 0 ? <p className="voice-count-line">{roster.length} in voice</p> : null}
                {narrow ? null : focusWarning}
              </div>
              {/* Outside voice, "microphone off" appears only in the Watch only hint. */}
              {inVoice ? <VoiceStatus state={{ ...state, listenOnly: listenOnly || micAway }} server={serverMute.says} /> : null}
            </div>
          )}

          <div className="voice-controls">
            {strip ? (
              <>
                <TalkControl voice={voice} silenced={silenced} serverMute={serverMute} buttonRef={talkButton} showKey={false} onRefused={sayAgain} />
                <ModeToggle voice={voice} />
                <MuteButton voice={voice} compact />
                <LeaveButton onLeave={leave} compact />
              </>
            ) : inVoice ? (
              <>
                <TalkControl voice={voice} silenced={silenced} serverMute={serverMute} buttonRef={talkButton} showKey />
                <div className="voice-media-controls">
                  <ModeToggle voice={voice} />
                  {state.watchOnly && !state.listenOnly && !state.viewer ? (
                    <button type="button" onClick={() => { void client.useMicrophone(openAudio()); }} disabled={state.phase !== 'connected'}>
                      Use microphone
                    </button>
                  ) : null}
                  <MuteButton voice={voice} />
                  <button type="button" className="voice-icon" aria-label={state.deafened ? 'Undeafen' : 'Deafen'} aria-pressed={state.deafened} onClick={() => { client.setDeafened(!state.deafened); }}>
                    <Glyph name={state.deafened ? 'headphonesOff' : 'headphones'} />
                    <VoiceIconLabel label={state.deafened ? 'Undeafen' : 'Deafen'} />
                  </button>
                  {canCamera ? <CameraButton voice={voice} /> : null}
                  {state.viewer ? null : <ShareButton voice={voice} />}
                  {state.viewing ? (
                    <button type="button" className="voice-icon" aria-label="Hide video" aria-pressed="true" onClick={() => { client.viewVideo(false); }}>
                      <Glyph name="camera" />
                      <VoiceIconLabel label="Hide video" />
                    </button>
                  ) : cameraCount > 0 ? (
                    <button ref={showVideoButton} type="button" className="voice-icon" aria-label={`Show video (${String(cameraCount)})`} onClick={() => { client.viewVideo(true); }}>
                      <Glyph name="camera" />
                      <VoiceIconLabel label={`Show video (${String(cameraCount)})`} />
                    </button>
                  ) : null}
                </div>
                {/* The detailed talk key, diagnostics and sharing notes are in
                    Voice options (issue #3185). They start closed on every join. */}
                <div className="voice-end-controls">
                  <button type="button" className="quiet voice-icon" aria-label="Voice options" {...optionButton}>
                    <Glyph name="options" />
                    <VoiceIconLabel label="Voice options" />
                  </button>
                  <LeaveButton onLeave={leave} />
                </div>
              </>
            ) : (
              <>
                <button ref={joinButton} type="button" className="primary" onClick={() => { voice.join(); }} disabled={!canJoin || voice.privateAudioBusy}>
                  <Glyph name="headphones" />
                  {/* One flex item, so the words and the channel read as one line of text (F17). */}
                  <span className="btn-text">Join voice {dest}</span>
                </button>
                <div className="voice-watch">
                  {/* What Watch only means is the button's tooltip and its
                      accessible description, so the strip stays one row
                      (issue #3366). A phone has no hover, and keeps the
                      words under the button. When joins are unavailable, the
                      notes below explain why. */}
                  <button type="button" onClick={() => { voice.watchOnly(elsewhere); }} disabled={!canJoin || voice.privateAudioBusy} aria-describedby={canJoin ? 'voice-watch-hint' : undefined} title={canJoin && !narrow ? watchOnlyHint : undefined}>
                    <span className="btn-text">Watch only {dest}</span>
                  </button>
                  {canJoin ? (
                    <p id="voice-watch-hint" className={narrow ? 'hint' : 'vh'}>{watchOnlyHint}</p>
                  ) : null}
                </div>
                {/* The private microphone test and its device are in Voice
                    options, offered only when Join is. */}
                {micTestOffered ? (
                  <div className="voice-end-controls">
                    <button type="button" className="quiet voice-icon" aria-label="Voice options" {...optionButton}>
                      <Glyph name="options" />
                      <VoiceIconLabel label="Voice options" />
                    </button>
                  </div>
                ) : null}
              </>
            )}
          </div>
        </div>
        {narrow && !strip ? focusWarning : null}
        {/* The compact strip announces the send state in a live region that
            stays mounted as a held press goes from waiting to sending. */}
        {strip && state.mode === 'ptt' && !listenOnly && !state.watchOnly ? (
          <span role="status" className="vh">{serverMute.says === null ? transmitLabel(state) : ''}</span>
        ) : null}
        {strip && saidOver !== null ? <p className="strip-said" aria-hidden="true">{saidOver}</p> : null}
        {strip && noMeter ? (
          <p role="status" className="hint strip-note">
            {meterStripNote}
          </p>
        ) : null}
        {strip && noPlayback ? <HearButton voice={voice} /> : null}
        {strip && hiddenMuted ? (
          <p role="status" className="hint strip-note">
            {hiddenMuteStripNote}
          </p>
        ) : null}
      </div>

      {/* A moderator's mute and its end are announced from a live region that is
          there before either. On screen they are the state line, or over the
          phone's strip, which has no room for one, for a moment. */}
      {ownRoom === null ? null : <span aria-live="polite" className="vh voice-server-said">{serverMuted ? mutedLine : serverMute.says === 'lifted' ? liftedLine : ''}</span>}

      <div id="voice-notes" className="voice-notes" hidden={strip} inert={covered}>
        {state.why === null ? null : <p role="status" className="hint">{state.why}</p>}
        {state.reportNote === 'rate_limited' ? <p role="status" className="hint">Too many talk reports; slow down</p> : null}
        {state.reportNote === 'retrying' ? <p role="status" className="hint">Reporting your talking is slow; retrying</p> : null}
        {inVoice ? (
          <>
            {!strip && noPlayback ? <HearButton voice={voice} /> : null}
            {cutOff ? <p role="status" className="hint">{cutOffNote}</p> : null}
            <CameraNote voice={voice} />
            {state.outputNote === null ? null : (
              <p role="status" className="hint">
                {state.outputNote}
              </p>
            )}
            {voice.volumesNote === null ? null : (
              <p role="status" className="hint">
                {voice.volumesNote}
              </p>
            )}
            {/* A switch that failed says why instead (state.why). */}
            {state.missing && state.why === null ? (
              <p role="status" className="hint">
                {missingNote}
              </p>
            ) : null}
            {noMeter ? (
              <p role="status" className="hint">
                {meterNote}
              </p>
            ) : null}
            {/* A phone page hidden muted the open microphone (issue #2877). */}
            {hiddenMuted ? (
              <p role="status" className="hint">
                {hiddenMuteNote}
              </p>
            ) : null}
            {/* Under a moderator's mute the way out it names is not one: those
                words go, and keep their room. */}
            {state.mode === 'ptt' && ownSilenced && !state.listenOnly && !state.watchOnly ? (
              <p id="voice-talk-why" className="hint">
                {state.deafened ? 'Hold to talk sends nothing while you are deafened.' : 'Hold to talk sends nothing while you are muted.'}{' '}
                <span className={serverMuted ? 'voice-unsaid' : undefined}>{state.deafened ? 'Undeafen to talk.' : 'Unmute to talk.'}</span>
              </p>
            ) : null}
            {/* Only live notices remain here; About talking and its sharing
                line are in Voice options. What is happening (a share, why one
                ended) is not hidden behind a disclosure. */}
            <ShareNotes voice={voice} onMore={more} othersShare={streams.length > 0} showLine={false} />
          </>
        ) : (
          <>
            {!canJoin && voice.secure && snapshot.kind === 'loading' ? (
              <p className="hint">Checking whether voice is available.</p>
            ) : null}
            {elsewhere ? <p className="hint">You are in voice on another device. Joining here moves your voice to this device.</p> : null}
            {theirStreams.length === 0 ? null : <p className="hint">{nameOf(people, theirStreams[0]?.principal ?? 0, viewer)} is sharing a screen. Join, or watch only, to see it.</p>}
            {!voice.secure ? (
              <p className="hint">Voice needs a secure page: use https, or localhost.</p>
            ) : presence?.available === false ? (
              <p className="hint">Voice is unavailable right now; chat still works.</p>
            ) : snapshot.kind === 'unreachable' ? (
              <p className="hint">Voice status unavailable: the server cannot be reached.</p>
            ) : snapshot.kind === 'gone' ? (
              <p className="hint">Voice status could not be read.</p>
            ) : null}
          </>
        )}
      </div>

      {/* Private, and only while not in voice, in Voice options: joining or
          closing the panel takes it out of the tree, which releases the
          microphone first. Offered only when Join is (a live connection,
          voice up), so a page that lost the server offers nothing to press
          here (P3-09; issue #3366). */}
      {micTestOffered ? (
        <Options panel={panel} onClose={onClose} onShrink={onShrink} sheet={sheet} onSheet={onSheet} open={options && !strip}>
          {options ? <MicTest /> : null}
        </Options>
      ) : null}

      {inVoice ? (
        <Options panel={panel} onClose={onClose} onShrink={onShrink} sheet={sheet} onSheet={onSheet} open={options && !strip} watchingShare={watchingShare}>
          <BrowserOptions
            voice={voice}
            micAway={micAway}
            open={options && !strip}
            sharable={sharable}
            about={about}
            others={others}
            cameraAllowed={cameraAllowed}
            onMore={more}
            diagnostics={joined === null ? null : (
              <VoiceDiagnostics
                key={joined}
                client={client}
                shown={shown}
                participants={others}
                sharing={state.share.kind === 'sharing'}
                watched={theirStreams
                  .filter(({ principal }) => state.watched.has(principal))
                  .map(({ principal }) => ({ principal, name: nameOf(people, principal, viewer) }))}
              />
            )}
          />
        </Options>
      ) : null}
      {staged === null ? stoppedNotice : null}
      {onStage === null ? null : stage === null ? onStage : createPortal(onStage, stage)}
    </section>
  );
}

// StripState is the first of the phone strip's four controls (issue #1028):
// where voice is, as a button that opens the Voice view, where the rest is.
// Its words are the state and the channel, on two short lines; a long name
// ends in an ellipsis. While this page's own camera is captured or sent, the
// state line says "Camera on", with the camera glyph in place of the dot
// (issue #1268, O10): from the local track alone, never from presence (S5),
// and for a capture not yet sent too, since the device is in use either way.
// The control stays one, and still opens the Voice view, where the Camera
// button is.
function StripState({
  phase,
  channel,
  camera,
  sending,
  muted,
  onOpen,
}: {
  readonly phase: Phase;
  readonly channel: string | null;
  readonly camera: boolean;
  readonly sending: boolean;
  // Muted by a moderator (issue #3609): "Muted" is drawn where "Sending" is,
  // which it never is meanwhile, with the shield in place of the dot. The
  // strip's live region says it in full.
  readonly muted: boolean;
  readonly onOpen: () => void;
}) {
  const word = muted ? <><Glyph name="shieldMic" />Muted</> : 'Sending';
  const going = phase === 'connecting' || phase === 'reconnecting';
  return (
    <button type="button" className={`voice-open${camera ? ' has-camera' : ''}${sending || muted ? ' talk-sending' : ''}${muted ? ' server-muted' : ''}`} onClick={onOpen}>
      {/* While Hold to talk sends, the button says "Sending" (issue #2691): at
          320 px Hold to talk can be only its glyph, and this is then the one
          visible word for it, while the channel still says who hears you. In
          voice it is drawn in place of "In voice", in one cell with it, so the
          button is as wide either way. With the camera on, "Camera on" stays
          and "Sending" is a line of its own under it, narrower than it, in
          the height the button already has. It is hidden from a screen
          reader, which hears the strip's live region instead; the button's
          name stays the same. */}
      <span className="voice-open-top">
        {camera ? (
          <span className="voice-open-phase camera-on">
            <Glyph name="camera" />
            Camera on
            {/* Where the connection is not up, the state is still read out. */}
            {phase === 'connected' ? null : <span className="vh">, {voicePhaseLabel[phase]}</span>}
          </span>
        ) : (
          <span className="voice-open-phase">{voiceStripLabel(phase)}</span>
        )}
        {camera ? null : <span className="voice-open-sending" aria-hidden="true">{word}</span>}
        {/* "Sending" keeps its room, unseen, while "Muted" is in its place:
            the narrower word would move the channel's name. */}
        {muted && !camera ? <span className="voice-open-sending unsaid" aria-hidden="true">Sending</span> : null}
      </span>
      {camera ? <span className="voice-open-sending with-camera" aria-hidden="true">{word}</span> : null}
      {channel === null ? null : (
        <>
          {/* The spaces are outside the spans, where a flex column draws
              none and the name still has them. */}
          {' '}
          <span className="vh">{going ? 'to' : 'in'}</span>{' '}
          {/* The unseen copy gives the button the channel's width when there
              is room, and none of it when there is not (app.css). */}
          <span className="voice-open-line">
            <span className="voice-open-size" aria-hidden="true">#{channel}</span>
            <span className="voice-open-where">#{channel}</span>
          </span>
        </>
      )}
    </button>
  );
}

// talkSending is whether Hold to talk is sending: audio leaves the page from a
// held press, with a microphone that is not muted. Only then does the button
// say "Talking" and fill, and the strip's state button say "Sending". Not
// while the connection is known to be interrupted (issue #3825): a press works
// then as ever, but nobody may hear it.
function talkSending(state: VoiceState, silenced: boolean): boolean {
  return state.mode === 'ptt' && state.transmitting && !state.lineDown && !silenced && !state.listenOnly && !state.viewer && !state.watchOnly;
}

// talkKeyNote is the talk key and when it works: the notes' line, and the
// description of Hold to talk.
function talkKeyNote(key: string): string {
  return `Talk key: ${keyLabel(key)}. It works only while this tab has focus, and not while you are typing.`;
}

// What Watch only does, said by its button (issue #3366).
const watchOnlyHint = 'Watch only: hear the room and see shares with your microphone off.';
// What Hold to talk says where the session cannot send.
const listenOnlyTalkNote = 'Hold to talk is off: this session is listen only.';
const viewerTalkNote = 'Hold to talk is off: you are watching beside your voice on another device.';
const watchOnlyTalkNote = 'Hold to talk is off: you are in Watch only. Use microphone to talk.';

// TalkControl is Hold to talk, or, with the open microphone, its level: the
// one way to talk, in the strip and in the Voice view alike. showKey draws the
// talk key on the button for a mouse; the phone's strip leaves it out and says
// "Talk" in place of "Hold to talk" (#3124), under the glyph as Open mic and
// Mute do, so the word is always drawn. The button's name stays "Hold to
// talk", and the state button says "Sending" (StripState).
function TalkControl({ voice, silenced, serverMute, buttonRef, showKey, onRefused }: {
  readonly voice: VoiceControl;
  readonly silenced: boolean;
  // A moderator's mute (issue #3609): the button keeps its place, its words and
  // its size, looks off, and says the line. A press sends nothing, and onRefused
  // is told of it where the line is not on screen.
  readonly serverMute: ServerMute;
  readonly onRefused?: () => void;
  readonly buttonRef: RefObject<HTMLButtonElement | null>;
  readonly showKey: boolean;
}) {
  const { state, client } = voice;
  // Without a microphone nothing can be sent: the key is not advertised, and
  // the description says why. The reason muted is only referenced while it is
  // drawn (the notes' #voice-talk-why), so no description points at nothing.
  const coarse = useCoarsePointer();
  const [fine] = useState(() => typeof window.matchMedia === 'function' && window.matchMedia('(pointer: fine)').matches);
  const serverMuted = serverMute.says === 'muted';
  const away = serverMuted || serverMute.hold;
  const press = () => {
    if (serverMuted) onRefused?.();
    client.press();
  };
  const cannot = serverMuted ? mutedLine : state.listenOnly || serverMute.hold ? listenOnlyTalkNote : state.viewer ? viewerTalkNote : state.watchOnly ? watchOnlyTalkNote : null;
  const why = silenced && cannot === null;
  // On a touch screen no keyboard key is named (F18); only a reason is said.
  const description = cannot ?? (coarse ? null : talkKeyNote(voice.talkKey));
  const transmitting = talkSending(state, silenced);
  const key = voice.talkKey === 'Backquote' ? '`' : keyLabel(voice.talkKey);
  if (state.mode !== 'ptt') {
    return (
      <span className="open-mic">
        <Glyph name="mic" />
        {/* In the phone's strip the words are only read out, and the meter
            has their room (issue #1028). */}
        <span className="open-mic-label">Open microphone</span>{' '}
        <meter min={0} max={1} value={state.level} aria-label="Microphone level" />
      </span>
    );
  }
  return (
    <>
      <button
        ref={buttonRef}
        type="button"
        className={transmitting ? 'talk transmitting' : 'talk'}
        aria-label="Hold to talk"
        aria-pressed={state.talking}
        disabled={state.listenOnly || state.watchOnly}
        // Muted or deafened it stays pressable (a press reaches the gate, which
        // is shut and sends nothing), but it looks off and says why in the note
        // below (UX-07).
        aria-disabled={silenced || away ? true : undefined}
        aria-describedby={[why ? 'voice-talk-why' : '', description === null ? '' : 'voice-talk-key'].filter((id) => id !== '').join(' ') || undefined}
        onPointerDown={(e) => { e.currentTarget.setPointerCapture(e.pointerId); press(); }}
        onPointerUp={() => { client.release(); }}
        onPointerCancel={() => { client.release(); }}
        // The keyboard holds it as a pointer does (issue #590): a held key
        // repeats, and only its first press counts. Focus moving away lets go,
        // as a lost pointer does.
        onKeyDown={(e) => {
          if (!holdKey(e) || e.repeat) return;
          e.preventDefault();
          press();
        }}
        onKeyUp={(e) => {
          if (holdKey(e)) client.release();
        }}
        onBlur={() => { client.release(); }}
        onContextMenu={(e) => { e.preventDefault(); }}
      >
        <Glyph name="mic" />
        <span className="talk-label" aria-hidden="true">
          <span hidden={transmitting}>{showKey ? 'Hold to talk' : 'Talk'}{showKey && fine && (cannot === null || away) ? <> <kbd>{key}</kbd></> : null}</span>
          <span hidden={!transmitting}>Talking</span>
        </span>
        {/* The tooltip says why it cannot send, or names the talk key where
            a keyboard is (never on a touch screen, F18), as the other voice
            controls' tooltips do (issue #3185). */}
        {cannot !== null ? <VoiceTooltip label={cannot} /> : coarse ? null : <VoiceTooltip label="Hold to talk" shortcut={key} />}
      </button>
      {/* The talk key is in the button's description as well as its tooltip,
          whether or not About talking in Voice options is open. */}
      {description === null ? null : <span id="voice-talk-key" hidden>{description}</span>}
    </>
  );
}

// ModeToggle is the one-tap switch between the open microphone and push to
// talk (issue #1244), in the bar and in the phone's strip. Pressed is the open
// microphone; the Voice options radios follow the same state. Listen-only and
// watch-only have no microphone to switch, as the radios are.
function ModeToggle({ voice }: { readonly voice: VoiceControl }) {
  const { state, client } = voice;
  const open = state.mode === 'open';
  // With no microphone, nothing is shown as on: not pressed, and disabled.
  const off = state.listenOnly || state.watchOnly;
  return (
    <button
      type="button"
      className="mode-toggle voice-icon"
      aria-label="Open mic"
      aria-pressed={open && !off}
      disabled={off}
      onClick={() => { client.setMode(open ? 'ptt' : 'open'); }}
    >
      <Glyph name="wave" />
      <VoiceIconLabel label="Open mic" />
    </button>
  );
}

// MuteButton is Mute. Deafened is muted too (UX-11), so Mute shows pressed and
// cannot be let go of. The choice made before is kept, and is back on
// Undeafen (issue #591, F13). The phone strip shortens the visible deafened
// label and keeps the reason in the accessible name.
function MuteButton({ voice, compact = false }: { readonly voice: VoiceControl; readonly compact?: boolean }) {
  const { state, client } = voice;
  const label = state.deafened ? 'Muted by deafen' : state.muted ? 'Unmute' : 'Mute';
  return (
    <button
      type="button"
      className={compact ? 'mute strip-mute voice-icon' : 'mute voice-icon'}
      aria-label={label}
      aria-pressed={state.muted || state.deafened}
      disabled={state.deafened}
      onClick={() => { client.setMuted(!state.muted); }}
    >
      <Glyph name={state.muted || state.deafened ? 'micOff' : 'mic'} />
      <span className="label">{compact && state.deafened ? 'Muted' : label}</span>
      <span className="voice-tooltip" aria-hidden="true">{label}</span>
    </button>
  );
}

// LeaveButton is Leave voice. It says whether it had focus when pressed, for
// where focus goes once the client has drained (issue #590). In the phone
// strip the visible label is shorter and the accessible name stays the same.
function LeaveButton({ onLeave, compact = false }: { readonly onLeave: (focused: boolean) => void; readonly compact?: boolean }) {
  return (
    <button
      type="button"
      className={compact ? 'danger strip-leave voice-icon' : 'danger voice-icon'}
      aria-label="Leave voice"
      onClick={(e) => {
        onLeave(document.activeElement === e.currentTarget);
      }}
    >
      <Glyph name="leave" />
      <span className="label">{compact ? 'Leave' : 'Leave voice'}</span>
      <span className="voice-tooltip" aria-hidden="true">Leave voice</span>
    </button>
  );
}

// Elsewhere is the line "3 in voice in #game-night", and a button that opens
// that channel (issue #596). It opens the channel and does nothing else: Join
// voice there is the viewer's next choice, not this button's.
function Elsewhere({ where, onOpen }: { readonly where: Busiest; readonly onOpen: (name: string) => void }) {
  const more = where.more === 0 ? '' : ` and ${String(where.more)} more ${where.more === 1 ? 'channel' : 'channels'}`;
  return (
    <p className="voice-elsewhere">
      <Glyph name="speaker" />
      <span>
        {where.count} in voice in #{where.name}
        {more}
      </span>{' '}
      <button
        type="button"
        onClick={() => {
          onOpen(where.name);
        }}
      >
        Open #{where.name}
      </button>
    </p>
  );
}

// How many chips a capped roster shows before "+N more" (issue #587).
// Each chip carries a class that CSS can hide without measuring the layout.
const phoneChips = 3;

// shownOnPhone is who a capped roster keeps: the viewer's own chip first
// (issue #641: otherwise a high principal id is among the "+N more" and the
// viewer cannot see themselves in the room), then the others in the order
// the roster has them. The list itself stays in that order.
function shownOnPhone(roster: readonly Occupant[], viewer: number): ReadonlySet<number> {
  const mine = roster.filter((o) => o.principal === viewer);
  const others = roster.filter((o) => o.principal !== viewer);
  return new Set([...mine, ...others].slice(0, phoneChips).map((o) => o.principal));
}

// RosterName is a chip's name (#2512). Where the roster clips it (such as
// half a row in the phone's Voice view), it ends in an ellipsis and becomes
// a tab stop: focus, a tap on the chip, Enter or Space show the whole name in
// a popover under it, and Escape or a press elsewhere closes it. Its
// accessible name is always the whole name. The element is the same span
// whether clipped or not, so a badge that comes or goes, narrowing or
// widening the name, neither closes the popover nor drops focus: a focused
// name stays a tab stop until it loses focus.
//
// Where the person has a menu (menu: a moderator's roster, #2832), the same
// span is its button whether clipped or not: a tap on the chip, Enter or Space
// open and close the menu, which says the whole name, so no popover does.
function RosterName({ name, menu }: { readonly name: string; readonly menu?: { readonly open: boolean; readonly toggle: () => void } | undefined }) {
  const text = useRef<HTMLSpanElement>(null);
  const popover = useRef<HTMLSpanElement>(null);
  const [clipped, setClipped] = useState(false);
  const [focused, setFocused] = useState(false);

  useLayoutEffect(() => {
    const el = text.current;
    if (el === null) return;
    // A capped roster's hidden names are 1px wide: nothing to show there.
    const measure = () => { setClipped(el.clientWidth > 1 && el.scrollWidth > el.clientWidth); };
    measure();
    if (typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    return () => { observer.disconnect(); };
  }, [name]);

  // jsdom has no popovers.
  const open = (el: HTMLElement | null): boolean => el !== null && typeof el.showPopover === 'function' && el.matches(':popover-open');
  const show = () => {
    const el = popover.current;
    const source = text.current;
    if (el === null || source === null || typeof el.showPopover !== 'function' || open(el)) return;
    el.showPopover({ source });
  };
  const live = menu !== undefined || clipped || focused;
  const press = menu === undefined ? show : menu.toggle;
  return (
    <>
      <span
        className="who" ref={text}
        role={live ? 'button' : undefined}
        tabIndex={live ? 0 : undefined}
        aria-expanded={menu?.open}
        onFocus={() => { setFocused(true); if (clipped) show(); }}
        onBlur={() => { setFocused(false); if (open(popover.current)) popover.current?.hidePopover(); }}
        onClick={() => { if (live) press(); }}
        onKeyDown={(event) => {
          if (!live || (event.key !== 'Enter' && event.key !== ' ')) return;
          // Activating the name is not talking: the talk key's window
          // listener never sees the press, even when it is Enter or Space.
          event.preventDefault();
          event.stopPropagation();
          if (!event.repeat) press();
        }}
      >{name}</span>
      {/* The whole name is drawn from data-name, so the chip's text and
          what is read out stay the name once. */}
      {live && menu === undefined ? <span ref={popover} popover="auto" className="voice-full-name" data-name={name} aria-hidden="true" /> : null}
    </>
  );
}

// occupantState is what someone's chip says of them: mute or deafen (the
// local connection's own for the viewer on this page, else presence's), and
// speaking or sending. Someone silenced is not marked, unless presence still
// sees another person send. The channel list's occupant rows say the same
// (issue #3365), so the two never disagree.
export function occupantState(o: Occupant, viewer: number, elsewhere: boolean, ownSilence: Silence | null | undefined, speaking: ReadonlySet<number>): { readonly silence: Silence | undefined; readonly mark: 'speaking' | 'sending' | undefined } {
  const local = o.principal === viewer && !elsewhere && ownSilence !== undefined;
  const silence = local ? ownSilence ?? undefined : voiceSilence(o);
  let mark: 'speaking' | 'sending' | undefined;
  // LiveKit takes nothing from somebody a moderator muted, whatever is still
  // reported of the moment before.
  if (o.serverMuted !== true && (silence === undefined || (!local && o.transmitting))) {
    if (speaking.has(o.principal)) mark = 'speaking';
    else if (o.transmitting) mark = 'sending';
  }
  return { silence, mark };
}

// Roster is who is in voice, with how many as its heading, which also names
// the list. A publisher in the room's live streams has a pill beside their
// name. The avatar, name and pill stay together as the rest of the chip wraps.
// Another person's speaking, mute or deafen is a word under the name, on a
// line of its own (#2692).
// The phone's Voice view and windows at 700 px and wider show everyone,
// with names. A phone watching a share scrolls the names on one row. A narrow
// native dock under Chat or Channels shows three chips, including the viewer,
// and "+N more" opens the rest. While in voice (reserve), if presence does not yet
// list it, the roster holds the page's own chip, invisible, in the slot the
// real one takes (the roster is in principal order): the real chip arrives with
// the next presence snapshot a moment after the join, and where the roster is
// above the controls a row that wrapped differently would push them (issue #2202).
// A moderator's roster is the same list, so nothing moves whenever their
// standing arrives (#2832): a tap on a person opens PersonSheet, their menu,
// which has Remove from voice, and a line beside the count says so.
export function Roster({ channel, channelId = null, mayModerate: standing, reserve = false, scrollable = false, roster, people, viewer, viewerName = '', elsewhere, ownSilence, speaking, liveStreams, volumes, onVolume, onMute }: {
  // The channel the roster belongs to, and whether the viewer may moderate it
  // (when not said, the standing in the channel on screen).
  readonly channel?: string;
  // Its id in the page's list, by which a mute for everyone names it too.
  readonly channelId?: number | null;
  readonly mayModerate?: boolean;
  readonly reserve?: boolean;
  readonly scrollable?: boolean;
  readonly roster: readonly Occupant[];
  readonly people: ReadonlyMap<number, Person>;
  readonly viewer: number;
  // The viewer's own name, from the signed-in identity; empty while unknown.
  readonly viewerName?: string;
  // The viewer listed is in voice on another page, not on this one.
  readonly elsewhere: boolean;
  // The local connection's mute or deafen takes precedence over presence.
  // Null says the local controls are off. Undefined uses room presence.
  readonly ownSilence?: Silence | null;
  readonly speaking: ReadonlySet<number>;
  readonly liveStreams?: ReadonlySet<number>;
  // How loud this page plays each person not at full volume.
  readonly volumes: ReadonlyMap<number, number>;
  // Set someone's volume and mute for the viewer, while this page is in voice.
  readonly onVolume?: SetVolume | undefined;
  readonly onMute?: SetMuted | undefined;
}) {
  const here = useMayModerate();
  const liftsOwn = useLiftsOwnMute();
  const moderated = (standing ?? here) && channel !== undefined;
  // Whose menu is open, in which channel's roster, and whether it asks to
  // confirm the removal. The name it opened with is for someone who has gone
  // and is no longer known.
  const [menu, setMenu] = useState<{ readonly id: number; readonly name: string; readonly channel: string; readonly channelId: number | null; readonly confirming: boolean } | null>(null);
  const menuName = menu === null ? '' : people.has(menu.id) ? nameOf(people, menu.id, viewer, false, viewerName) : menu.name;
  const holder = useRef<HTMLDivElement>(null);
  const sheet = useRef<HTMLDivElement>(null);
  const nameButton = (id: number) => holder.current?.querySelector<HTMLElement>(`li[data-principal="${String(id)}"] .who`);
  const closeMenu = (id: number) => {
    setMenu(null);
    // Someone removed is gone from the list: the next name takes the focus.
    (nameButton(id) ?? holder.current?.querySelector<HTMLElement>('li:not(.reserved) .who'))?.focus();
  };
  // A menu goes with its person, the viewer's standing or the channel: a
  // question about one room is never answered for another. A removal being
  // confirmed stays when they leave, to say how it went. Before paint: the
  // focused control is still there, so we can tell whose focus it was.
  const stale = menu !== null && (!moderated || menu.channel !== channel || menu.channelId !== channelId || (!menu.confirming && !roster.some((o) => o.principal === menu.id)));
  useLayoutEffect(() => {
    if (!stale) return;
    if (sheet.current?.contains(document.activeElement) === true) closeMenu(menu.id);
    else setMenu(null);
  });
  const [all, setAll] = useState(false);
  const more = roster.length - phoneChips;
  const capped = more > 0 && !all;
  const kept = shownOnPhone(roster, viewer);
  // The page's own chip, before presence lists it (issue #2202): the real
  // chip's markup, name included, unseen, inert and hidden from assistive
  // technology, in the slot where the real one will sort (by principal, as the
  // roster is), so the row wraps now and not a moment after the join.
  const unlisted = reserve && !roster.some((o) => o.principal === viewer);
  const holderClass = scrollable ? 'voice-who scroll-roster' : 'voice-who';
  const ownName = nameOf(people, viewer, viewer, false, viewerName);
  const placeholder = (
    <li key="held" className="me reserved" aria-hidden="true" inert>
      <span className="face"><Face id={viewer} name={ownName} /></span>
      {/* The real chip's name carries the empty flag slot (#3124): held too, so the row is as tall now as then. */}
      <span className="named"><span className="who">{nameOf(people, viewer, viewer, elsewhere, viewerName)}</span><Flag text={undefined} own /></span>
      <AgentVoiceMark kind={people.get(viewer)?.kind} />
    </li>
  );
  const slot = roster.findIndex((o) => o.principal > viewer);
  const heldAt = slot < 0 ? roster.length : slot;
  if (roster.length === 0 && menu === null) {
    return unlisted ? (
      <div className={`${holderClass} reserved`} aria-hidden="true" inert>
        <span className="voice-count">1 in voice</span>
        <ul className="voice-roster">{placeholder}</ul>
      </div>
    ) : null;
  }
  return (
    <div ref={holder} className={holderClass}>
      <h2 id="voice-count" className="voice-count">
        {roster.length} in voice
      </h2>
      {moderated ? <p className="voice-who-hint">Tap a person for options</p> : null}
      <ul id="voice-roster" aria-labelledby="voice-count" tabIndex={scrollable ? 0 : undefined} className={capped ? 'voice-roster capped' : 'voice-roster'}>
        {roster.flatMap((o, i) => {
          const { silence, mark } = occupantState(o, viewer, elsewhere, ownSilence, speaking);
          const name = nameOf(people, o.principal, viewer, elsewhere, viewerName);
          const sharing = liveStreams?.has(o.principal) === true;
          const moderatedHere = o.serverMuted === true;
          const labels = [silence, moderatedHere ? mutedByModerator : undefined, sharing ? sharingLabel : undefined].filter(Boolean);
          // The viewer's own chip says it too, as "you · talking" or "you ·
          // muted" (#3124): a ring or a corner dot alone is not a word. Their
          // own sending counts as talking, as their own controls say.
          const own = o.principal === viewer;
          const flag = moderatedHere ? 'moderated' : own ? silence ?? (mark === undefined ? undefined : 'speaking') : silence ?? (mark === 'speaking' ? mark : undefined);
          const face = (
            <span className="face">
              <Face id={o.principal} name={people.get(o.principal)?.name ?? nameOf(people, o.principal, viewer, false, viewerName)} />
              {/* One activity badge per chip (#2198, UI-talk-4). A remote
                  microphone the poller still sees sending keeps its dot in
                  the wide roster. A narrow roster shows mute or deafen in
                  the same spot when both states are present. */}
              {mark === undefined ? null : <Dot text={mark} />}
              {moderatedHere ? <ServerMuted decorative={o.principal !== viewer} /> : silence === undefined ? null : <VoiceSilence silence={silence} decorative={o.principal !== viewer} />}
            </span>
          );
          const open = menu?.id === o.principal;
          const who = <RosterName name={name} menu={!moderated ? undefined : { open, toggle: () => {
            if (open) closeMenu(o.principal);
            else setMenu({ id: o.principal, name: nameOf(people, o.principal, viewer, false, viewerName), channel, channelId, confirming: false });
          } }} />;
          const named = <span className="named">{who}<Flag text={flag} own={own} /></span>;
          return [
          unlisted && i === heldAt ? placeholder : null,
          (
          <li key={o.principal} data-principal={o.principal} aria-label={labels.length === 0 ? undefined : [name, ...labels].join(', ')} className={[mark ?? '', kept.has(o.principal) ? '' : 'beyond', o.principal === viewer ? 'me' : ''].filter((c) => c !== '').join(' ') || undefined}
            onClick={(event) => {
              // The whole chip is a touch target for the name. The agent mark
              // and the open popover keep their normal interactions.
              if (event.target instanceof Element && event.target.closest('button, .who, .voice-full-name, .agent-voice-tip') === null) {
                event.currentTarget.querySelector<HTMLElement>('.who[role="button"]')?.click();
              }
            }}
          >
            {/* The same elements whether or not they share, so the name
                keeps its focus and popover as LIVE comes and goes (#2512);
                the plain wrappers take no part in the layout. */}
            <span className={sharing ? 'live-occupant' : 'occupant'}>
              {face}
              <span className={sharing ? 'live-name' : 'occupant-name'}>{named}{sharing ? <LiveBadge named /> : null}</span>
            </span>
            <AgentVoiceMark kind={people.get(o.principal)?.kind} />
            <Said text={mark} />
            {/* Others' claims; the person's own camera is said from their
                own track, in the strip (S5). */}
            {o.camera && o.principal !== viewer ? <Tag text="camera" glyph="camera" /> : null}
            {o.principal === viewer ? null : <VolumeTag volume={volumes.get(o.principal)} />}
          </li>
          ),
        ];})}
        {unlisted && heldAt === roster.length ? placeholder : null}
      </ul>
      {menu === null ? null : (
        <PersonSheet
          key={menu.id}
          boxRef={sheet}
          name={menuName}
          id={menu.id}
          channel={channelNamed(menu.channel, menu.channelId)}
          mayNotMute={menu.id === viewer && !liftsOwn}
          onClose={() => { closeMenu(menu.id); }}
          // A press elsewhere closes it where the press was; one on its own
          // chip is that chip's, which closes it.
          onOutside={(target) => { if (nameButton(menu.id)?.closest('li')?.contains(target) !== true) setMenu(null); }}
          onRemove={() => { setMenu({ ...menu, confirming: true }); }}
          confirm={menu.confirming ? <ModerationConfirm op="kickVoice" channel={menu.channel} channelId={menu.channelId ?? undefined} id={menu.id} name={menuName} onClose={() => { closeMenu(menu.id); }} /> : null}
        >
          {menu.id === viewer || onVolume === undefined || onMute === undefined ? null : (
            <PersonVolume id={`voice-person-volume-${String(menu.id)}`} principal={menu.id} name={menuName} volume={volumes.get(menu.id)} sharing={liveStreams?.has(menu.id) === true} onVolume={onVolume} onMute={onMute} />
          )}
        </PersonSheet>
      )}
      {more > 0 ? (
        <button type="button" className="voice-more quiet" aria-expanded={all} aria-controls="voice-roster" onClick={() => { setAll(!all); }}>
          {all ? 'Show fewer' : `+${String(more)} more`}
        </button>
      ) : null}
    </div>
  );
}

// PersonSheet is a person's menu in a moderator's roster on a phone (#2832):
// what the channel list's occupant menu holds on a wide window (#3365), their
// volume and Mute for me (children), Mute for everyone, and Remove from voice, which asks the same
// confirmation. It rests on the phone's navigation, over the page like Voice
// options, so it moves nothing and is away from the chip that opened it. The
// confirmation takes its place, with Cancel where Remove from voice was, so a
// second tap there removes nobody.
// It opens with focus on Close. Escape, Close, or a press outside closes it;
// a press outside does not close a confirmation, which may have an answer yet
// to show.
function PersonSheet({ boxRef, name, id, channel, mayNotMute, confirm, onClose, onOutside, onRemove, children }: {
  readonly boxRef: RefObject<HTMLDivElement | null>;
  readonly name: string;
  readonly id: number;
  readonly channel: ChannelRef | null;
  // The viewer's own menu, who could not lift their own mute (issue #3609).
  readonly mayNotMute: boolean;
  readonly confirm: ReactNode;
  readonly onClose: () => void;
  readonly onOutside: (target: Node) => void;
  readonly onRemove: () => void;
  readonly children: ReactNode;
}) {
  const closeButton = useRef<HTMLButtonElement>(null);
  const outsideRef = useRef(onOutside);
  outsideRef.current = onOutside;
  const confirming = confirm !== null;
  useEffect(() => { closeButton.current?.focus(); }, []);
  useEffect(() => {
    if (confirming) return;
    const outside = (event: Event) => {
      const target = event.target;
      if (target instanceof Node && boxRef.current?.contains(target) !== true) outsideRef.current(target);
    };
    document.addEventListener('pointerdown', outside);
    return () => { document.removeEventListener('pointerdown', outside); };
  }, [boxRef, confirming]);
  return (
    <div
      ref={boxRef}
      role="group"
      aria-label={`${name} in voice`}
      className="voice-person-sheet"
      onKeyDown={(event) => {
        if (event.key !== 'Escape' || confirming) return;
        event.preventDefault();
        event.stopPropagation();
        onClose();
      }}
    >
      {confirm ?? (
        <>
          <div className="voice-options-head">
            <p className="voice-person-sheet-name">{name}</p>
            <button ref={closeButton} type="button" onClick={onClose}>Close</button>
          </div>
          {children === null ? null : <div className="voice-volumes">{children}</div>}
          <MuteForEveryone channel={channel} id={id} name={name} mayNot={mayNotMute}>
            <button type="button" className="danger" aria-label={`Remove ${name} from voice`} onClick={onRemove}>Remove from voice</button>
          </MuteForEveryone>
        </>
      )}
    </div>
  );
}

// Nobody turned down: the roster while this page is not in voice.
const noVolumes: ReadonlyMap<number, number> = new Map();
// Nobody speaking: the channel list's room while its speech is not live.
const noSpeakers: ReadonlySet<number> = new Set();

// VolumeTag says on a chip that this page plays the person at other than
// full volume (issue #661), or that the viewer muted them (issue #3575).
function VolumeTag({ volume }: { readonly volume: number | undefined }) {
  const words = volumeWords(volume);
  if (words === null) return null;
  return <Tag text={words} glyph={mutedForYou(volume) ? 'speakerOff' : 'speaker'} />;
}

// The tap that lets the browser play the channel. startAudio is called inside
// the click itself: no await, timer or effect comes before it, or the browser
// no longer counts it as the gesture.
function HearButton({ voice }: { readonly voice: VoiceControl }) {
  return (
    <button type="button" onClick={() => { voice.client.startAudio(); }}>
      {hearLabel}
    </button>
  );
}

export const hearLabel = 'Tap to hear the channel';

// What the notes say while the microphone is missing.
export const cutOffNote = 'Voice server unreachable. You may be cut off.';
export const missingNote = 'Your microphone was disconnected. Choose a microphone in Voice options.';
// The open microphone listens through the level meter; a browser that refused the
// audio context behind it leaves the gate shut (push to talk is unaffected).
// The strip, which has one row and hides the notes, says it shorter.
export const meterNote = 'Open microphone needs the level meter, which this browser would not start, so nothing is sent. Switch to Push to talk.';
export const meterStripNote = 'Open mic needs the level meter; use Push to talk.';

// The values of the microphone list: System default, a device by id, and
// the entry shown while nothing is chosen (the microphone went), so that
// choosing any other, System default included, is a change. A device id is
// the browser's own string, so it is set apart by a prefix.
const systemDefault = 'system';
const devicePrefix = 'device:';
const unchosen = '';

export const followsNote = "System default follows your computer's sound settings.";

// MicrophoneChoice is the choice of microphone in Voice options: in voice
// with the microphone, the list and the device in use. In watch only nothing
// is listed: the list is read only once the microphone is used, as it is
// when the browser does not name its devices.
function MicrophoneChoice({ voice }: { readonly voice: VoiceControl }) {
  const { state, client } = voice;
  if (state.listenOnly) return null;
  const list = state.microphones;
  const live = state.phase === 'connected' || state.phase === 'reconnecting';
  if (state.watchOnly || list === null || !live) {
    return <p className="hint">Microphones are listed once you use your microphone.</p>;
  }
  const chosen = state.microphone;
  const listed = chosen === null || list.some((m) => m.id === chosen.id);
  const value = state.missing || !listed ? unchosen : chosen === null ? systemDefault : devicePrefix + chosen.id;
  const inUse = state.inUse === null ? undefined : list.find((m) => m.id === state.inUse);
  return (
    <div className="voice-device">
      <label htmlFor="voice-microphone">Microphone</label>
      <select
        id="voice-microphone"
        value={value}
        onChange={(e) => {
          const v = e.target.value;
          if (v === unchosen) return;
          if (v === systemDefault) {
            void client.chooseMicrophone(null);
            return;
          }
          const picked = list.find((m) => devicePrefix + m.id === v);
          if (picked !== undefined) void client.chooseMicrophone(picked);
        }}
      >
        {value === unchosen ? (
          <option value={unchosen} disabled>
            Choose a microphone
          </option>
        ) : null}
        <option value={systemDefault}>System default</option>
        {list.map((m) => (
          <option key={m.id} value={devicePrefix + m.id}>
            {m.label}
          </option>
        ))}
      </select>
      {inUse === undefined ? null : <p className="hint">In use: {inUse.label}</p>}
      {chosen === null ? <p className="hint">{followsNote}</p> : null}
    </div>
  );
}

// What Voice options says where the speakers cannot be chosen, and where the
// browser lists none but the default (issue #660).
export const noOutputChoice = 'This browser plays sound on its default output.';
export const noOtherOutputs = 'This browser lists no other speakers yet.';

// SpeakersChoice is the choice of speakers in Voice options: System default
// first, then each output the browser lists, the one in use selected. One in
// use that is not listed (the browser names none yet) is shown as well, so
// that the list says what is in use.
function SpeakersChoice({ voice }: { readonly voice: VoiceControl }) {
  const { state, client } = voice;
  if (!state.outputSelection) return <p className="hint">{noOutputChoice}</p>;
  const list = state.outputs ?? [];
  const inUse = state.output;
  const shown = inUse === null || list.some((o) => o.id === inUse.id) ? list : [...list, inUse];
  return (
    <div className="voice-device">
      <label htmlFor="voice-speakers">Speakers</label>
      <select
        id="voice-speakers"
        value={inUse === null ? systemDefault : devicePrefix + inUse.id}
        onChange={(e) => {
          const v = e.target.value;
          if (v === systemDefault) {
            void client.chooseOutput(null);
            return;
          }
          const picked = shown.find((o) => devicePrefix + o.id === v);
          if (picked !== undefined) void client.chooseOutput(picked);
        }}
      >
        <option value={systemDefault}>System default</option>
        {shown.map((o) => (
          <option key={o.id} value={devicePrefix + o.id}>
            {o.label}
          </option>
        ))}
      </select>
      {list.length === 0 ? <p className="hint">{noOtherOutputs}</p> : null}
    </div>
  );
}

// The voice processing switch (issue #659): its words, the note said while it
// is off, and the hint by the open microphone's level.
export const processingLabel = 'Voice processing (echo cancellation, noise suppression, automatic gain)';
export const processingOffNote = 'Off: your microphone is sent as it is.';
export const processingUseNote =
  'Use this for a virtual microphone (such as one a text-to-speech program provides) or a studio microphone. With speakers rather than headphones, others may hear themselves.';
export const thresholdHint = 'Without automatic gain your level may differ: check the meter and set the level.';

// The strip and compact call header share this implementation (issue #1498).
export { transmitLabel } from './VoiceStatus';

// releaseLabel names a release delay for people.
export function releaseLabel(ms: number): string {
  return `${String(ms)} ms`;
}

// The filters, by the names the switch gives them.
const filterNames: readonly (readonly [keyof Processing, string])[] = [
  ['echoCancellation', 'echo cancellation'],
  ['noiseSuppression', 'noise suppression'],
  ['autoGainControl', 'automatic gain'],
];

// reportedNote says what a capture made with processing off reports: off, or
// the filters the browser kept on. A browser that does not say, of a filter
// it did not keep, is not said to have turned it off.
export function reportedNote(reported: Processing | null): string | null {
  if (reported === null) return null;
  const kept = filterNames.filter(([key]) => reported[key] === true).map(([, name]) => name);
  if (kept.length > 0) {
    const last = kept.pop() ?? '';
    const names = kept.length === 0 ? last : `${kept.join(', ')} and ${last}`;
    return `Your browser kept ${names} on.`;
  }
  return filterNames.every(([key]) => reported[key] === false) ? processingOffNote : null;
}

// ProcessingChoice is the voice processing switch, for the microphone chosen,
// and while it is off what the capture says and when to use it.
function ProcessingChoice({ voice }: { readonly voice: VoiceControl }) {
  const { state, client } = voice;
  const said = state.processing ? null : reportedNote(state.reported);
  return (
    <div className="voice-processing">
      <label>
        <input
          type="checkbox"
          checked={state.processing}
          onChange={(e) => {
            void client.setProcessing(e.target.checked);
          }}
        />
        {processingLabel}
      </label>
      {said === null ? null : <p className="hint">{said}</p>}
      {state.processing ? null : <p className="hint">{processingUseNote}</p>}
    </div>
  );
}

// CameraButton is Camera, with aria-pressed, as Mute is. Turning it off is
// the button, Tab and Enter; nothing turns it on but a press of it.
function CameraButton({ voice }: { readonly voice: VoiceControl }) {
  const { state, client } = voice;
  const on = cameraOn(state.camera);
  const stopping = state.camera.kind === 'stopping';
  return (
    <button
      type="button"
      className="voice-icon"
      aria-label="Camera"
      aria-pressed={on}
      disabled={stopping || (!on && state.phase !== 'connected')}
      onClick={() => {
        if (on) void client.stopCamera();
        else void client.startCamera(onPhoneCamera() ? 'phone' : 'desktop');
      }}
    >
      <Glyph name="camera" />
      <VoiceIconLabel label="Camera" />
    </button>
  );
}

// CameraNote says what the camera is doing, or why it stopped or did not
// start, in words (design §7.2).
function CameraNote({ voice }: { readonly voice: VoiceControl }) {
  const note = cameraNote(voice.state.camera);
  if (note === null) return null;
  return (
    <p role="status" className="hint camera-note">
      {note}
    </p>
  );
}

// The values of the camera list: a device by id, and the entry shown while
// nothing listed is chosen. There is no default entry: a camera is never
// taken by its place or as the default (N7).
const cameraPrefix = 'camera:';

// CameraChoice is the choice of camera in Voice options, under the
// microphone's. The cameras are listed once the browser names them, which is
// after the camera, or its test, was allowed.
function CameraChoice({ voice }: { readonly voice: VoiceControl }) {
  const { state, client } = voice;
  const list = state.cameras;
  const chosen = state.cameraChoice;
  if (list === null) {
    return (
      <p className="hint">
        {chosen === null ? 'Cameras are listed once you turn on your camera or test it.' : `Camera: ${chosen.label === '' ? 'your chosen camera' : chosen.label}. Cameras are listed once you turn on your camera or test it.`}
      </p>
    );
  }
  const listed = chosen !== null && list.some((c) => c.id === chosen.id);
  const value = listed ? cameraPrefix + chosen.id : unchosen;
  const inUse = state.cameraInUse === null ? undefined : list.find((c) => c.id === state.cameraInUse);
  return (
    <div className="voice-device">
      <label htmlFor="voice-camera">Camera</label>
      <select
        id="voice-camera"
        value={value}
        onChange={(e) => {
          const picked = list.find((c) => cameraPrefix + c.id === e.target.value);
          if (picked !== undefined) void client.chooseCamera(picked);
        }}
      >
        {value === unchosen ? (
          <option value={unchosen} disabled>
            {chosen === null ? 'Choose a camera' : 'Your chosen camera is not connected'}
          </option>
        ) : null}
        {list.map((c) => (
          <option key={c.id} value={cameraPrefix + c.id}>
            {c.label}
          </option>
        ))}
      </select>
      {chosen !== null && !listed ? <p className="hint">Your chosen camera is not connected.</p> : null}
      {inUse === undefined ? null : <p className="hint">In use: {inUse.label}</p>}
    </div>
  );
}

// CameraOptions is the camera's part of Voice options: why there is none, or
// the picker and, while the camera is off, its private test.
function CameraOptions({ voice, open, cameraAllowed }: { readonly voice: VoiceControl; readonly open: boolean; readonly cameraAllowed: boolean }) {
  const { state, client } = voice;
  if (state.watchOnly) return <p className="hint">{watchOnlyCamera}</p>;
  // A camera that was on when the microphone's permission went stays on, and
  // keeps its choice (issue #3565).
  if (state.listenOnly && !cameraOn(state.camera)) return <p className="hint">{listenOnlyCamera}</p>;
  if (!cameraAllowed) return <p className="hint">{cameraOffForYou}</p>;
  const off = !cameraOn(state.camera);
  return (
    <>
      <CameraChoice voice={voice} />
      {/* Drawn only while the options are open and the camera is off:
          closing them takes the test out of the tree, which stops it. */}
      {open && off ? (
        <CameraTest
          choose={() => client.cameraToUse()}
          chosen={state.cameraChoice?.id ?? ''}
          onCaptured={() => {
            client.refreshCameras();
          }}
        />
      ) : null}
    </>
  );
}

// Whether el is inside a dialog or aria-modal element that is not the panel
// and not shut away: another modal has the focus (the switcher, Settings).
function inOtherModal(el: Element | null, panel: Element | null): boolean {
  const modal = el === null ? null : el.closest('[role="dialog"], [role="alertdialog"], [aria-modal="true"]');
  return modal !== null && modal !== panel && modal.closest('[hidden], [inert]') === null;
}

const tabbable = 'a[href], button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), [tabindex]:not([tabindex="-1"])';
// A press on a control or its label can activate it even if the browser
// leaves focus on the body. Count programmatically focusable elements too.
const pressControl = 'a[href], area[href], button, input, select, textarea, label, summary, iframe, audio[controls], video[controls], [tabindex], [contenteditable=""], [contenteditable="true"], [contenteditable="plaintext-only"]';

function isDrawn(control: HTMLElement): boolean {
  return (control.offsetParent !== null || control.getClientRects().length > 0) && getComputedStyle(control).visibility === 'visible';
}

// The controls of the panel that Tab reaches, in order: enabled and drawn.
function panelTabbables(panel: HTMLElement): HTMLElement[] {
  const visible = Array.from(panel.querySelectorAll<HTMLElement>(tabbable)).filter(isDrawn);
  // A radio group is one Tab stop. If none is checked, use the focused
  // radio when already in the group, or the first one when entering it.
  return visible.filter((control) => {
    if (!(control instanceof HTMLInputElement) || control.type !== 'radio' || control.name === '') return true;
    const group = visible.filter((c): c is HTMLInputElement =>
      c instanceof HTMLInputElement && c.type === 'radio' && c.name === control.name && c.form === control.form);
    return control === (group.find((radio) => radio.checked) ?? group.find((radio) => radio === document.activeElement) ?? group[0]);
  });
}

// After a nested confirmation closes, the preferred radio can be disabled
// while its command runs. Keep focus in the disclosure in either case.
export function focusOptionsControl(panel: HTMLElement, radio: HTMLInputElement | null): void {
  const target = radio !== null && !radio.matches(':disabled') && isDrawn(radio) ? radio : panelTabbables(panel)[0] ?? panel;
  target.focus();
}

// The next control after the button in its own row (Leave voice, say), as Tab
// would reach it, or null.
function tabbablesAfter(button: HTMLElement): HTMLElement | null {
  const row = button.parentElement;
  if (row === null) return null;
  const all = Array.from(row.querySelectorAll<HTMLElement>(tabbable));
  const next = all[all.indexOf(button) + 1];
  return next ?? null;
}

// The browser and helper-backed panels share the disclosure and sheet rules.
export function useOptionsDisclosure({ hidden, capturing = false, toAbout = false, native = false }: {
  readonly hidden: boolean;
  readonly capturing?: boolean;
  readonly toAbout?: boolean;
  readonly native?: boolean;
}) {
  const [options, setOptions] = useState(false);
  // The Voice options button: Escape returns focus to it, and a press on it is
  // its own toggle, not an outside press (issue #2189).
  const optionsButton = useRef<HTMLButtonElement>(null);
  const optionsPanel = useRef<HTMLDivElement>(null);
  // The toggle can be inert while a sheet is open. Close and Escape restore
  // focus after the panel closes. An outside press waits for its release.
  const focusBack = useRef(false);
  // The release listeners outlive the open panel's dismissal listeners.
  const outsidePress = useRef<AbortController | null>(null);
  useLayoutEffect(() => () => { outsidePress.current?.abort(); }, []);
  useLayoutEffect(() => {
    if (options || hidden) outsidePress.current?.abort();
  }, [options, hidden]);
  const closeOptions = useCallback(() => {
    focusBack.current = true;
    setOptions(false);
  }, []);
  // A layout change may hide the anchor or call for a modal sheet (issue
  // #2189). Close the disclosure so a sheet only opens by a press. Return
  // focus to the toggle if it was in the panel and the toggle is available.
  const shrinkOptions = useCallback(() => {
    // The button may be inert or covered at that moment (a modal over it): then
    // focus stays where it is.
    const button = optionsButton.current;
    focusBack.current = optionsPanel.current?.contains(document.activeElement) === true && button !== null && button.closest('[inert]') === null;
    setOptions(false);
  }, []);
  // Whether the open panel is a bottom sheet (set by Options from its place).
  const [sheet, setSheet] = useState(false);
  // What the lobby says of the sheet (VoiceSheet), read here for the press
  // below and for the sheet's own handling after it.
  const { report, blocked, behind } = useContext(VoiceSheet);
  // Escape and an outside press close Voice options. Escape while the talk
  // key is being chosen only cancels that, as Change talk key says.
  useEffect(() => {
    if (!options || hidden) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented || capturing) return;
      // Settings or re-authentication is over the panel (behind): Escape is
      // theirs, even when focus has fallen to the body and their own handler
      // is not on its path.
      if (behind) return;
      closeOptions();
    };
    // Focus reaching the share quality menu's button closes the panel, so the
    // menu, which paints over it, is not drawn on top of an open panel.
    //
    // The anchored panel is a popover, not a modal: focus moving to anything
    // else than the panel or its own button closes it, where focus went (it is
    // not moved), so no control is left focused under it, covered. Only focus
    // gained counts (focusin): the window losing focus, a native picker or the
    // talk key capture moves none. Not while something is over the panel
    // (behind), and not as a sheet, which is modal and has the rest inert.
    const onFocus = (e: FocusEvent) => {
      const at = e.target;
      if (!(at instanceof Element)) return;
      if (at.closest('.share-chooser') !== null) setOptions(false);
      // Focus going into another modal (the quick switcher, whose field takes
      // it before the lobby has said it is over the panel) is not leaving it:
      // the panel stays open beneath, and Escape from that modal returns.
      else if (!sheet && !behind && !capturing && optionsPanel.current?.contains(at) !== true && optionsButton.current?.contains(at) !== true && !inOtherModal(at, optionsPanel.current)) setOptions(false);
    };
    // Keep the pointer identity for the compatibility mousedown. Dismissing
    // there also keeps the usual click on touch browsers.
    let pointerDown: PointerEvent | null = null;
    const onPointerDown = (e: PointerEvent) => { pointerDown = e; };
    const onPress = (e: MouseEvent) => {
      const { target: at, button } = e;
      const pointerId = pointerDown?.target === at && pointerDown.button === button ? pointerDown.pointerId : undefined;
      pointerDown = null;
      if (!(at instanceof Node)) return;
      if (optionsPanel.current?.contains(at) === true || optionsButton.current?.contains(at) === true) return;
      // Settings or re-authentication is over the panel (behind): a press on
      // them, their Close and their backdrop among them, is theirs, and the
      // panel stays open beneath, to take focus back when they go.
      if (behind) return;
      // Controls get their usual focus and click. On other space, wait for
      // release before recovering focus so a held press can turn into a
      // text selection. The lobby handles focus on view changes.
      const element = at instanceof Element ? at : at.parentElement;
      if (element?.closest(pressControl) == null) {
        outsidePress.current?.abort();
        const pending = new AbortController();
        outsidePress.current = pending;
        const matchesPointer = (event: MouseEvent) => pointerId === undefined || !('pointerId' in event) || event.pointerId === pointerId;
        const stranded = (el: EventTarget | null) => el === null || el === document.body || (el instanceof Node && optionsPanel.current?.contains(el) === true);
        const onRelease = (event: MouseEvent) => {
          if (event.button !== button || !matchesPointer(event) || (event.type === 'click' && event.detail === 0)) return;
          pending.abort();
          if (!stranded(document.activeElement) || window.getSelection()?.isCollapsed === false) return;
          const toggle = optionsButton.current;
          if (toggle !== null && toggle.closest('[hidden], [inert]') === null) toggle.focus();
        };
        const listen = { signal: pending.signal };
        document.addEventListener('pointerup', onRelease, listen);
        document.addEventListener('mouseup', onRelease, listen);
        document.addEventListener('click', onRelease, listen);
        document.addEventListener('pointercancel', (event) => {
          if (matchesPointer(event)) pending.abort();
        }, listen);
        // A later press of this button means the original release was missed.
        document.addEventListener('mousedown', (event) => {
          if (event.button === button) pending.abort();
        }, { ...listen, capture: true });
        document.addEventListener('focusin', (event) => {
          if (!stranded(event.target)) pending.abort();
        }, listen);
      }
      setOptions(false);
    };
    document.addEventListener('keydown', onKey);
    document.addEventListener('pointerdown', onPointerDown, true);
    document.addEventListener('mousedown', onPress);
    document.addEventListener('focusin', onFocus);
    return () => {
      document.removeEventListener('keydown', onKey);
      document.removeEventListener('pointerdown', onPointerDown, true);
      document.removeEventListener('mousedown', onPress);
      document.removeEventListener('focusin', onFocus);
    };
  }, [options, hidden, capturing, closeOptions, behind, sheet]);

  useEffect(() => {
    if (options) return;
    if (!hidden && focusBack.current) optionsButton.current?.focus();
    focusBack.current = false;
  }, [options, hidden]);

  // The sheet is modal (role dialog, aria-modal). The voice section makes
  // its controls and notes inert, and the lobby does the same for the rest
  // of the page through VoiceSheet. The phone's navigation stays available
  // as a way out. A sheet opens with focus on Close, unless More about
  // sharing takes it to the notes. In the anchored disclosure the dock
  // stays in the tab order. Close stays available and keeps its focus when
  // a resize or scroll turns the sheet into the anchored disclosure.
  // Re-authentication closes either placement.
  const covered = options && !hidden && sheet && !blocked;
  useEffect(() => {
    if (!covered) return;
    report(true);
    return () => { report(false); };
  }, [covered, report]);
  useEffect(() => {
    if (blocked && options) setOptions(false);
  }, [blocked, options]);
  // Close whenever the panel goes out of sight, such as switching to Chat
  // or leaving voice. Returning to the section starts with it closed. The
  // lobby recovers focus on view switches, and Leave voice has its own
  // handoff when it goes away.
  useEffect(() => {
    if (options && hidden) setOptions(false);
  }, [options, hidden]);
  // A foreign dialog can take focus before the lobby reports behind.
  const inForeignModal = () => inOtherModal(document.activeElement, optionsPanel.current);
  useEffect(() => {
    if (!covered || toAbout || behind || inForeignModal()) return;
    if (optionsPanel.current?.contains(document.activeElement) === true) return;
    optionsPanel.current?.querySelector<HTMLElement>('.voice-options-close')?.focus();
    // Behind: Settings was opened over the sheet and has closed again, and the
    // focus the sheet lost to the dock's inert is given back to it.
  }, [covered, toAbout, behind]);
  // If the sheet becoming a popover leaves focus on the body, give it back
  // to Close, which is also available in Watch only.
  const wasCovered = useRef(false);
  useEffect(() => {
    if (wasCovered.current && !sheet && options && !hidden && !blocked && !behind && document.activeElement === document.body) {
      optionsPanel.current?.querySelector<HTMLElement>('.voice-options-close')?.focus();
    }
    wasCovered.current = covered;
  }, [covered, sheet, options, hidden, blocked, behind]);

  // Opened with the keyboard, the anchored panel takes focus at its first
  // control. The bar containing its toggle can be inert while a sheet is
  // open, so the panel is farther down the DOM. A sheet takes focus at its
  // Close, and More about sharing at the notes. A pointer leaves focus on
  // the anchored panel's toggle.
  const byKeyboard = useRef(false);
  useEffect(() => {
    if (!options) {
      byKeyboard.current = false;
      return;
    }
    if (!byKeyboard.current || toAbout) return;
    byKeyboard.current = false;
    const panel = optionsPanel.current;
    if (panel === null || panel.classList.contains('sheet')) return;
    panelTabbables(panel)[0]?.focus();
  }, [options, toAbout]);
  // Tab order of a disclosure, kept inside the anchored panel: Shift+Tab from
  // its first control goes back to the button (the panel stays open), and Tab
  // from its last goes on to what follows the button, which closes it.
  useEffect(() => {
    const panel = optionsPanel.current;
    if (!options || sheet || panel === null) return;
    const onTab = (e: KeyboardEvent) => {
      // While the talk key is being chosen the capture has every key, Tab
      // and Shift+Tab among them, and focus stays put.
      if (e.key !== 'Tab' || e.defaultPrevented || capturing) return;
      const list = panelTabbables(panel);
      const at = document.activeElement;
      if (e.shiftKey && at === list[0]) {
        e.preventDefault();
        optionsButton.current?.focus();
      } else if (!e.shiftKey && at === list[list.length - 1]) {
        const after = optionsButton.current === null ? null : tabbablesAfter(optionsButton.current);
        if (after === null) {
          // Join can be disabled in the desktop dock. Let Tab proceed
          // through the page and dismiss the panel even in that case.
          if (native) setOptions(false);
          return;
        }
        e.preventDefault();
        after.focus();
      }
    };
    panel.addEventListener('keydown', onTab);
    return () => {
      panel.removeEventListener('keydown', onTab);
    };
  }, [options, sheet, capturing, native]);

  const button = {
    ref: optionsButton,
    'aria-expanded': options,
    'aria-controls': 'voice-options',
    onKeyDown: (e: KeyEvent<HTMLButtonElement>) => {
      // Tab from the button enters the open anchored panel, which follows
      // the dock controls in the DOM.
      const panel = optionsPanel.current;
      if (e.key !== 'Tab' || e.shiftKey || !options || sheet || panel === null || capturing) return;
      const first = panelTabbables(panel)[0];
      if (first === undefined) return;
      e.preventDefault();
      first.focus();
    },
    onClick: (e: PressEvent<HTMLButtonElement>) => {
      // Enter and Space click with no pointer (detail 0): put focus inside
      // the disclosure. A pointer press leaves it on the button.
      if (!options) byKeyboard.current = e.detail === 0;
      setOptions(!options);
    },
  };
  return { options, setOptions, covered, button, panel: optionsPanel, onClose: closeOptions, onShrink: shrinkOptions, sheet, onSheet: setSheet };
}

// Voice options: the less used choices, out of the strip. A panel over the
// page above the voice section, not a row in it (issue #2189): opening it moves
// nothing under it. It is fixed, so the dock's own scroll does not clip it;
// it fits between the top bar and dock on wide layouts, or opens as a bottom
// sheet where there is too little room above the section.
export function Options({ panel, onClose, onShrink, sheet, onSheet, open, anchor, watchingShare = false, children }: {
  readonly panel: RefObject<HTMLDivElement | null>;
  // Closes the panel and returns focus to its button.
  readonly onClose: () => void;
  // Closes the panel for the window having changed under it: it was anchored
  // and would now be a sheet.
  readonly onShrink: () => void;
  // Whether the panel is drawn as a bottom sheet, which is a modal dialog.
  readonly sheet: boolean;
  // Says whether the panel is drawn as a bottom sheet.
  readonly onSheet: (sheet: boolean) => void;
  readonly open: boolean;
  // The desktop toggle, in the row the panel must keep clear.
  readonly anchor?: RefObject<HTMLButtonElement | null>;
  readonly watchingShare?: boolean;
  readonly children: ReactNode;
}) {
  // The panel's bounds follow the voice section, dock and top bar while open:
  // CSSOM custom properties, which the page's CSP allows where a style
  // attribute would not.
  useLayoutEffect(() => {
    const el = panel.current;
    const section = el?.parentElement;
    if (!open || !el || !section) return;
    // The whole controls row, not the toggle's own group: that group
    // (.voice-end-controls) is display: contents on a wide window, so it has
    // no box, and an all-zero rectangle would read as a row out of view.
    const toggle = anchor?.current;
    const controls = toggle?.closest<HTMLElement>('.voice-controls') ?? toggle?.parentElement ?? undefined;
    const dock = section.closest('.dock');
    const lobby = section.closest('.lobby');
    const topbar = lobby?.querySelector(':scope > .top-group > .topbar');
    // Whether the panel was anchored when last placed: null until it is first.
    let anchored: boolean | null = null;
    let phone = false;
    let madeRoom = false;
    const place = () => {
      const r = section.getBoundingClientRect();
      const view = document.documentElement.clientHeight;
      const nav = document.querySelector('.phone-nav')?.getBoundingClientRect();
      const navTop = nav === undefined ? view : Math.min(view, nav.top);
      // Same breakpoint as the phone layout in phone.ts. On wide layouts
      // the bottom of the top bar includes any shell strip or banner above it.
      const narrow = window.innerWidth < 700;
      const headerBottom = narrow ? 0 : Math.max(0, topbar?.getBoundingClientRect().bottom ?? 0);
      const dockTop = narrow ? navTop : dock?.getBoundingClientRect().top ?? navTop;
      // The desktop panel follows the toggle's whole controls row. On a
      // short Voice view, it can open below the row if there is more room
      // there. Both placements keep the controls clear even when the
      // helper's device list grows. Reserve the nav's space in either case.
      const row = controls?.getBoundingClientRect();
      const bottom = Math.min(row?.top ?? r.top, dockTop, navTop);
      const belowTop = Math.max(headerBottom, row?.bottom ?? 0);
      const below = row === undefined ? 0 : navTop - belowTop;
      const above = bottom - headerBottom;
      const opensBelow = row !== undefined && bottom < view * 0.4 && below > above;
      const room = opensBelow ? below : above;
      // Where the section's top leaves less than 40% of the window above it
      // (or is itself above the window, as a scrolled dock can leave it), the
      // browser panel is a bottom sheet. On desktop, the sheet shares the
      // anchored bounds and is modal only on a narrow Voice view with little
      // room on either side of the controls.
      // A short phone watching a share needs room for the diagnostics and
      // their toggle together. Use the sheet if the compact dock leaves less.
      const sheetThreshold = watchingShare && narrow ? Math.max(320, view * 0.4) : view * 0.4;
      const sheet = (opensBelow ? below : bottom) < sheetThreshold && (row === undefined || narrow);
      // A short window's page can be scrolled so far that the desktop's row has
      // too little room above it only for that (#2846). Opening the panel then
      // brings the row down to the navigation, once, and measures again. The
      // panel is anchored if that made room, and the controls stay in use.
      if (sheet && narrow && row !== undefined && anchored === null && !madeRoom) {
        madeRoom = true;
        const down = navTop - row.bottom;
        if (down > 0 && above + down >= sheetThreshold) {
          window.scrollBy({ top: -down, behavior: 'instant' });
          place();
          return;
        }
      }
      const rowOutOfView = row !== undefined && view > 0 && (row.bottom <= 0 || row.top >= navTop);
      // Close on entering the narrow layout, losing the anchor, or when
      // the open disclosure would turn into a modal.
      if (rowOutOfView || (anchored === true && (sheet || (narrow && !phone)))) {
        onShrink();
        return;
      }
      anchored = !sheet;
      phone = narrow;
      el.classList.toggle('sheet', sheet);
      onSheet(sheet);
      // The sheet rests on the phone's navigation, which stays in reach.
      el.style.setProperty('--vo-sheet-bottom', `${String(Math.max(0, view - navTop))}px`);
      el.style.setProperty('--vo-left', `${String(Math.max(0, r.left))}px`);
      el.style.setProperty('--vo-width', `${String(r.width)}px`);
      el.style.setProperty('--vo-bottom', `${String(Math.max(0, view - bottom))}px`);
      el.style.setProperty('--vo-room', `${String(Math.max(0, room))}px`);
      if (row !== undefined) {
        el.classList.toggle('below', opensBelow);
        el.style.setProperty('--vo-top', `${String(belowTop)}px`);
      }
    };
    place();
    window.addEventListener('resize', place);
    window.addEventListener('scroll', place, true);
    const watch = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(place);
    watch?.observe(section);
    if (dock !== null) watch?.observe(dock);
    if (lobby !== null) watch?.observe(lobby);
    if (topbar != null) watch?.observe(topbar);
    if (controls !== undefined) watch?.observe(controls);
    // A banner inserted above the lobby can move every anchor while their
    // sizes stay the same in an already overflowing window.
    const shell = lobby?.parentElement;
    const shellChanges = new MutationObserver(place);
    if (shell != null) shellChanges.observe(shell, { childList: true });
    return () => {
      window.removeEventListener('resize', place);
      window.removeEventListener('scroll', place, true);
      watch?.disconnect();
      shellChanges.disconnect();
    };
  }, [open, panel, onSheet, onShrink, anchor, watchingShare]);
  // Make a closing native launcher inert before key setup checks focus.
  return (
    <div
      ref={panel}
      id="voice-options"
      className={anchor === undefined ? 'voice-options popover' : 'voice-options popover native'}
      hidden={!open}
      inert={anchor !== undefined && !open}
      tabIndex={-1}
      role={sheet ? 'dialog' : undefined}
      aria-modal={sheet ? true : undefined}
      aria-labelledby={sheet ? 'voice-options-title' : undefined}
    >
      {/* The heading and Close are shared by the sheet and the popover. */}
      <div className="voice-options-head">
        <h2 id="voice-options-title">Voice options</h2>
        <button type="button" className="voice-options-close" onClick={onClose}>Close</button>
      </div>
      {children}
    </div>
  );
}

function BrowserOptions({ voice, micAway, open, sharable, about, others, cameraAllowed, diagnostics, onMore }: {
  readonly voice: VoiceControl;
  // The microphone was taken away by a moderator's mute: it is not in use.
  readonly micAway: boolean;
  readonly open: boolean;
  readonly cameraAllowed: boolean;
  // Everyone else in the room joined, by name, for their volumes.
  readonly others: readonly Other[];
  // Whether the full share notes and the About talking sharing line are said.
  readonly sharable: boolean;
  readonly about: RefObject<HTMLElement | null>;
  readonly diagnostics: ReactNode;
  readonly onMore: () => void;
}) {
  const { state, client, features } = voice;
  const coarse = useCoarsePointer();
  return (
    <>
      {/* Where the strip no longer says it (issue #2198, UI-talk-3). */}
      {microphoneCaptured(state) && !micAway ? <p className="hint">This page is using your microphone.</p> : null}
      <MicrophoneChoice voice={voice} />
      <CameraOptions voice={voice} open={open} cameraAllowed={cameraAllowed} />
      <SpeakersChoice voice={voice} />
      <VolumeList others={others} volumes={state.volumes} note={voice.volumesNote} onVolume={voice.setVolume} onMute={voice.setMuted} />
      <fieldset className="voice-mode" disabled={state.listenOnly || state.watchOnly}>
        <legend>Microphone</legend>
        <label>
          <input type="radio" name="voice-mode" checked={state.mode === 'ptt'} onChange={() => { client.setMode('ptt'); }} />
          Push to talk
        </label>
        <label>
          <input type="radio" name="voice-mode" checked={state.mode === 'open'} onChange={() => { client.setMode('open'); }} />
          Open microphone
        </label>
        <ProcessingChoice voice={voice} />
      </fieldset>
      {state.mode === 'ptt' ? (
        <>
          {/* How long the microphone stays open after the key comes up, so
              the last word is not cut (issue #965). */}
          <label className="threshold">
            Release delay
            <input
              type="range"
              min={0}
              max={maxTail}
              step={releaseStep}
              value={state.releaseDelay}
              aria-valuetext={releaseLabel(state.releaseDelay)}
              onKeyDown={(e) => {
                // A browser's own page step varies; here it is 250 ms (F22).
                if (e.key !== 'PageUp' && e.key !== 'PageDown') return;
                e.preventDefault();
                voice.setReleaseDelay(clampTail(state.releaseDelay + (e.key === 'PageUp' ? releasePage : -releasePage)));
              }}
              onChange={(e) => { voice.setReleaseDelay(Number(e.target.value)); }}
            />
            <output>{releaseLabel(state.releaseDelay)}</output>
          </label>
        </>
      ) : (
        <>
          <label className="threshold">
            Level that opens the microphone
            <input
              type="range"
              min={0.02}
              max={0.6}
              step={0.01}
              value={state.threshold}
              aria-describedby={state.processing ? undefined : 'voice-threshold-hint'}
              onChange={(e) => { client.setThreshold(Number(e.target.value)); }}
            />
          </label>
          {/* Without automatic gain a quiet microphone may not reach the
              level, and a noisy room may (issue #659). */}
          {state.processing ? null : (
            <p id="voice-threshold-hint" className="hint">
              {thresholdHint}
            </p>
          )}
        </>
      )}
      <p className="hint">
        The talk key works only while this tab has focus, and not while you are typing. On Linux, conch-voice has a global talk key. On a phone, audio continues
        only while the page is open on screen.
      </p>
      {sharable || (features.canShare && state.share.kind !== 'idle') ? (
        <section id="voice-share-about" ref={about} tabIndex={-1} className="voice-about" aria-labelledby="voice-share-about-title">
          <h3 id="voice-share-about-title">Sharing your screen</h3>
          <label>
            Share resolution
            <select
              value={state.shareQuality.resolution}
              aria-describedby="voice-share-estimate"
              onChange={(e) => {
                const resolution = e.target.value as ShareResolution;
                void client.setShareQuality({ ...state.shareQuality, resolution });
              }}
            >
              {shareResolutionChoices(state.shareQualityV3).map((resolution) => (
                <option key={resolution} value={resolution}>{resolutionWords[resolution]}</option>
              ))}
            </select>
          </label>
          <label>
            Share frame rate
            <select
              value={state.shareQuality.frameRate}
              disabled={state.shareQuality.resolution === 'auto'}
              onChange={(e) => {
                const frameRate = Number(e.target.value) as ShareFrameRate;
                void client.setShareQuality({ ...state.shareQuality, frameRate });
              }}
            >
              {shareFrameRates.map((frameRate) => (
                <option key={frameRate} value={frameRate}>{String(frameRate)} fps</option>
              ))}
            </select>
          </label>
          <p id="voice-share-estimate" className="hint">
            {resolutionWords[state.shareQuality.resolution]}: {estimateWords(state.shareQuality)}.
            {state.shareQuality.resolution === 'auto' ? ` ${autoNote}` : null}
          </p>
          <p className="hint">{soundNote(features)}</p>
          <p className="hint">{ownPageNote}</p>
        </section>
      ) : null}
      <section id="voice-talk-key-options" className="voice-option-section" aria-labelledby="voice-talk-key-title">
        <h3 id="voice-talk-key-title">Talk key</h3>
        <p className="hint talk-key-note">
          Talk key: {keyLabel(voice.talkKey)}.{' '}
          {state.mode === 'ptt' ? (
            <button type="button" onClick={() => { voice.capture(!voice.capturing); }}>
              {voice.capturing ? 'Press a key or Mouse 4/5 (Escape cancels)' : 'Change talk key'}
            </button>
          ) : 'Open microphone needs no talk key.'}
        </p>
      </section>
      <section id="voice-diagnostics-options" className="voice-option-section" aria-labelledby="voice-diagnostics-title">
        <h3 id="voice-diagnostics-title">Voice diagnostics</h3>
        {diagnostics}
      </section>
      <section id="voice-about-talking" className="voice-option-section" aria-labelledby="voice-about-talking-title">
        <h3 id="voice-about-talking-title">About talking</h3>
        {state.mode === 'ptt' && !state.listenOnly && !state.watchOnly && !coarse ? <p className="hint talk-key-note">{talkKeyNote(voice.talkKey)}</p> : null}
        {sharable ? (
          <p className="hint share-line">
            {shortShareNote(features)}{' '}
            <button type="button" className="more" aria-controls="voice-share-about" onClick={onMore}>More about sharing</button>
          </p>
        ) : null}
      </section>
    </>
  );
}

// ShareButton is the sharer's one control in the strip: Share screen, or Stop
// sharing while a share is starting, live or resuming. Other people's streams
// no longer disable it; only a disconnected phase does (voice-multi-share.md
// §5.1, §7.1, issue #1509; the old one-sharer refusal was issue #591, F14).
function ShareButton({ voice }: { readonly voice: VoiceControl }) {
  const { state, client, features } = voice;
  const cautionId = useId();
  const caution = cautionFor(state.shareQuality);
  const share = state.share;
  // A share that was live when the microphone's permission went goes on, and
  // can still be stopped (issue #3565).
  if ((state.listenOnly && share.kind === 'idle') || !features.canShare || share.kind === 'stopping') return null;
  if (share.kind === 'idle') return (
    <span className="share-split">
      <button type="button" className="voice-icon" aria-label="Share screen" onClick={() => { client.startShare(); }} disabled={state.phase !== 'connected'} aria-describedby={caution === null ? undefined : cautionId}>
        <Glyph name="screen" />
        <VoiceIconLabel label="Share screen" />
      </button>
      {/* Share screen reads the Source 60 caution through its description.
          The menu alone displays it, keeping the strip and menu anchor fixed (#2604). */}
      <span id={cautionId} hidden>{caution}</span>
      <ShareQualityMenu quality={state.shareQuality} v3={state.shareQualityV3} onChoose={(next) => { void client.setShareQuality(next); }} />
    </span>
  );
  return (
    <button type="button" className="sharing voice-icon" aria-label="Stop sharing" onClick={() => { client.stopShare(); }}>
      <Glyph name="screenStop" />
      <VoiceIconLabel label="Stop sharing" />
    </button>
  );
}

// StoppedNote is "You stopped sharing.", which the sharer knows already: it
// goes after stoppedFor, and at once when anyone's share starts, and then
// stays gone however long the other share lasts (issue #642, N03).
function StoppedNote({ text, othersShare }: { readonly text: string; readonly othersShare: boolean }) {
  const [gone, setGone] = useState(false);
  if (othersShare && !gone) setGone(true);
  useEffect(() => {
    const timer = window.setTimeout(() => { setGone(true); }, stoppedFor);
    return () => {
      window.clearTimeout(timer);
    };
  }, []);
  return gone ? null : <p role="status" className="hint">{text}</p>;
}

// ShareNotes is what the sharer's side says: what sound a share will carry and
// what it shows, before the picker opens; what is happening; and why the last
// share ended. Before a share that is one line (issue #600), and More about
// sharing opens Voice options at the full notes. Other live streams no longer
// suppress that line or the picker (voice-multi-share.md §7.1, #1509).
// A claim refused at the six-stream cap says so here; the old busy refusal and
// its who-shares line are gone (voice-multi-share.md §4, §5.1; issue #591, F14).
function ShareNotes({ voice, onMore, othersShare, showLine = true }: { readonly voice: VoiceControl; readonly onMore: () => void; readonly othersShare: boolean; readonly showLine?: boolean }) {
  const { state, features, client } = voice;
  const share = state.share;
  if (state.listenOnly && share.kind === 'idle') return null;
  const inCall = state.phase !== 'idle' && state.phase !== 'stopped';
  // The one-line sharing note is behind About talking in Voice options.
  const line = !showLine ? null : (
    <p className="hint share-line">
      {shortShareNote(features)}{' '}
      <button type="button" className="more" aria-controls="voice-options" onClick={onMore}>More about sharing</button>
    </p>
  );
  // A browser that cannot share is told so in one sentence, and there is no
  // more to say about sharing.
  if (!features.canShare) return <p className="hint">{soundNote(features)}</p>;
  switch (share.kind) {
    case 'sharing':
      return (
        <>
          <p role="status" className="sharing-note">{sharedNote(share.audio, features)}</p>
          <ShareReadout client={client} direction="sent" prefix="Sending: " asked={state.shareQuality.resolution === 'auto' ? share.settled : { resolution: state.shareQuality.resolution, frameRate: state.shareQuality.frameRate }} />
          <ShareCaptureWarning stalled={state.shareCaptureStalled} client={client} />
          {share.resumed === true ? <p className="hint">{resumedNote}</p> : null}
        </>
      );
    case 'resuming':
      return <p role="status">{share.reconnecting === true ? reconnectingNote : resumingNote}</p>;
    case 'claiming':
    case 'picking':
    case 'publishing':
      return <p role="status">{share.kind === 'picking' ? 'Choose what to share in the browser\'s window.' : 'Starting your share…'}</p>;
    case 'stopping':
      return <p role="status">Stopping your share…</p>;
    case 'idle':
      return (
        <>
          {line}
          {share.ended === null ? null : share.ended === 'self' ? <StoppedNote key="self" text={endedNote(share.ended, inCall)} othersShare={othersShare} /> : <p role="status" className="hint">{endedNote(share.ended, inCall)}</p>}
        </>
      );
  }
}
