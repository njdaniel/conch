// The call view (ADR-015, design §7.4, §7.7; multi-share
// voice-multi-share.md §7.1, issue #1509): the room's cameras and one tile per
// live stream, drawn on the stage (stage.ts). The people's tiles are drawn only
// while the person asked for video, by turning their own camera on or by "Show
// video (n)", and never for them when someone else turns a camera on (O8); the
// room's cameras are received only then (connection.ts viewVideo). Live
// streams put their tiles on the stage whether or not the person asked for
// video, to offer Watch stream, but no stream's sound or full picture is
// received until the person asks to watch it (an unwatched tile's live
// preview is its preview layer alone, StreamPreview.tsx, #2556), and no camera
// with them: without video asked for, the stage holds
// the stream tiles alone, and Hide video and the people's filters are not
// offered.
//
// While there are at most nine camera and stream tiles, each person in voice
// gets a tile: their camera, or their initial, their name and "Camera off" in a
// compact frame. "Hide non-video participants" leaves out every camera-off
// tile, the viewer's included, and is remembered in this browser. People keep
// join order, with the viewer last, and streams keep claim-start order; nothing
// reorders while someone speaks: the speaking person's tile gets a ring and the
// word "speaking", and focus stays where it was. Tiles show a mute or deafen
// icon while either control is on, alongside activity the poller still sees.
// Someone else's tile has Mute for me (issue #3575) on its bottom right corner,
// in its controls once enlarged, and none when compact; muted, it says "muted
// by you" beside their name with a crossed speaker, never the crossed
// microphone of their own mute. The grid is gridOf's. Camera
// video is muted, plays inline and starts by itself: a camera has no sound. The
// person's own tile is mirrored, by a class, and "Hide self-view" hides that
// tile alone.
//
// A tile with a camera is a button, "Enlarge {name}'s video"; a watched stream
// has "Focus {name}'s screen". The tile takes the main area, the rest go in a
// strip, and focus moves to it. Escape, or "Back to grid", returns, with focus
// back on the tile it came from. An enlarged camera has Full screen, as a share
// has; inside full screen Escape is the browser's, and leaves full screen only.
// Someone else's camera has Pop out, and Return while it is out, where the
// browser offers picture-in-picture (issue #1954; a share's is ShareView's):
// on its picture's corner in the grid and the strip, and in the enlarged
// tile's controls after Full screen, which stays the next stop from it. The person's own camera never has
// it, nor does a compact strip's tile, whose picture is too small to carry
// it. The camera ending, or the tile going, puts the picture back.
// If the enlarged tile goes, the view returns to the grid, and focus that was
// on the tile goes to what is left of it (a stream's still card), else to Hide
// video, or without it to the first control left, or to the view itself.
//
// The focused stream is the client's (VoiceState.focusedShare), the one choice
// that both draws it on the stage and lifts its layer cap, however it was
// chosen: Focus, a phone's Watch or its switcher. An enlarged camera is this
// view's own, and focusing either clears the other. A focused stream is the
// main picture and the other tiles are the strip. A watched stream keeps the
// same keyed element whether in the grid, focused, in the strip or compact, so
// moving it never starts it again or loses its volume and mute. While the view
// is closed only the focused watched stream is drawn, and the wrappers around it
// take no part in the layout. On a phone one stream is watched and focused at a
// time, with a switcher between sharers in the open view.
//
// A polite live region says someone else's camera starting or stopping while
// the view is open, and says a Compact or Expand press once (issue #1498). If
// filtering the last camera closes it, the stopping words stay until their usual
// timeout. The person's own camera is CameraNote's (VoicePanel.tsx), and is not
// said twice.
import { useCallback, useEffect, useLayoutEffect, useRef, useState, type KeyboardEvent as KeyEvent, type ReactElement, type RefObject } from 'react';
import { Avatar, Glyph } from '../Icons';
import { usePhone } from '../phone';
import type { VoiceClient, VoiceState } from './connection';
import { gridOf } from './gridOf';
import { fullscreenVideo } from './fullscreen';
import { LeaveFullScreen } from './LeaveFullScreen';
import { AgentVoiceMark } from '../Identity';
import type { PrincipalKind } from '../schema/principal';
import { LiveBadge, sharingLabel } from './LiveBadge';
import { mutedByYou, mutedForYou, muteName, muteWords } from './PersonVolume';
import { usePictureInPicture } from './pictureInPicture';
import type { Occupant } from './presence';
import { mutedByModerator, mutedByModeratorTitle, type ServerMute, mutedByModeratorShort } from './serverMute';
import { ServerMuted, VoiceSilence, voiceSilence, type Silence } from './VoiceSilence';
import { VoiceStatus } from './VoiceStatus';
import type { SetMuted } from './volumes';

// How many tiles this view draws: camera and stream tiles share the grid cap,
// which matches the room's camera cap (voiceCameraCap,
// internal/server/voice_camera.go; voice-multi-share.md §7.1).
export const maxTiles = 9;

// Keep in sync with the focused-share layout for the smallest landscape phones in app.css.
const shortLandscape = '(max-width: 600px) and (max-height: 360px) and (orientation: landscape)';

// Tile is one person or live stream in the grid. A share supplies its own
// player through render; watched and startedAt carry its subscription and
// ordering state (voice-multi-share.md §7.1, issue #1509).
export interface Tile {
  readonly principal: number;
  readonly name: string;
  readonly me: boolean;
  // Whether the person holds a camera claim (presence); for the person
  // themself, whether their own track is captured, which is what the page
  // shows them (S5).
  readonly camera: boolean;
  readonly silence?: Silence;
  // Muted for everyone by a moderator (issue #3609).
  readonly serverMuted?: boolean;
  readonly transmitting?: boolean;
  readonly kind?: 'person' | 'share';
  // What conchd's record says the person is, which marks an agent (#3245).
  readonly principalKind?: PrincipalKind | null;
  readonly watched?: boolean;
  readonly startedAt?: string;
  readonly render?: (focus: (() => void) | undefined, compact: boolean, onExpand: (() => void) | undefined, showCompactPublisher: boolean) => ReactElement;
}

// callTiles is who gets a person tile: everyone in voice while they and the
// stream tiles fit within maxTiles, in join order with the viewer last; with
// more, the people whose cameras are on, as many as fit beside the streams.
// hideNonVideo leaves out every camera-off person first. hidden is how many
// cameras did not fit (voice-multi-share.md §7.1, issue #1509).
export function callTiles(roster: readonly Occupant[], viewer: number, ownCamera: boolean, nameOf: (principal: number) => string, viewerName = '', hideNonVideo = false, streamCount = 0): { readonly tiles: readonly Tile[]; readonly hidden: number } {
  const ordered = [...roster].sort((a, b) => {
    if ((a.principal === viewer) !== (b.principal === viewer)) return a.principal === viewer ? 1 : -1;
    const at = Date.parse(a.joinedAt) - Date.parse(b.joinedAt);
    return Number.isNaN(at) || at === 0 ? a.principal - b.principal : at;
  });
  const all = ordered.map((o) => {
    const me = o.principal === viewer;
    const silence = voiceSilence(o);
    return { principal: o.principal, name: me ? (viewerName === '' ? 'You' : viewerName) : nameOf(o.principal), me, camera: me ? ownCamera : o.camera, transmitting: o.transmitting, ...(silence === undefined ? {} : { silence }), ...(o.serverMuted === true ? { serverMuted: true } : {}) };
  });
  const eligible = hideNonVideo ? all.filter((t) => t.camera) : all;
  const limit = Math.max(0, maxTiles - streamCount);
  if (eligible.length <= limit) return { tiles: eligible, hidden: 0 };
  const cameras = eligible.filter((t) => t.camera);
  return { tiles: cameras.slice(0, limit), hidden: Math.max(0, cameras.length - limit) };
}

// The words of a tile and its states.
export const enlargeName = (t: Tile): string => (t.me ? 'Enlarge your video' : `Enlarge ${t.name}'s video`);
export const enlargedWords = (t: Tile): string => (t.me ? 'Your video is enlarged' : `${t.name}'s video is enlarged`);
export const popOutName = (t: Tile): string => `Pop out ${t.name}'s video`;
export const returnName = (t: Tile): string => `Return ${t.name}'s video to the stage`;
export const cameraOnWords = (name: string): string => `${name}'s camera is on`;
export const cameraOffWords = (name: string): string => `${name}'s camera is off`;

// A person and their stream have distinct keys despite sharing a principal id.
const keyOf = (t: Tile): string => `${t.kind === 'share' ? 'share' : 'person'}:${String(t.principal)}`;

// Where focus goes once the view has drawn: the enlarged tile; the enlarge
// or focus button of the tile it came from; or Hide video, when the enlarged
// tile went with focus in it.
type FocusTo =
  | { readonly kind: 'main' }
  | { readonly kind: 'tile'; readonly key: string }
  | { readonly kind: 'gone'; readonly key: string };

// How long the live region keeps what it said.
export const saidFor = 5000;

// Others' cameras that are on, by principal, as one key that changes when
// the set does.
interface Cameras {
  readonly key: string;
  readonly names: ReadonlyMap<number, string>;
}

function camerasOf(tiles: readonly Tile[]): Cameras {
  const on = tiles.filter((t) => t.kind !== 'share' && !t.me && t.camera);
  return { key: on.map((t) => String(t.principal)).sort().join(','), names: new Map(on.map((t) => [t.principal, t.name])) };
}

// changed says what changed between two sets of cameras, in the order the
// tiles are in.
function changed(before: Cameras, now: Cameras): string {
  const said: string[] = [];
  for (const [principal, name] of now.names) if (!before.names.has(principal)) said.push(cameraOnWords(name));
  for (const [principal, name] of before.names) if (!now.names.has(principal)) said.push(cameraOffWords(name));
  return said.join('. ');
}

// CallView draws camera and stream tiles and marks live sharers from room
// presence. It preserves players and focus as tiles move between the grid,
// main area and strip (design §7.4, §7.7). Its
// docked compact layout is an in-memory choice, changed only by its button;
// neither navigation nor a camera or speaker changes it (issue #1498, O8).
export function CallView({ client, state, serverMute = null, tiles, viewer = tiles.find((t) => t.me)?.principal, liveStreams, hidden, open, viewed = state.channel, onOpen, nameOf, onMute, hideNonVideo = false, onHideNonVideo = () => undefined, keepSaid = false }: {
  readonly client: VoiceClient;
  readonly state: VoiceState;
  // What the viewer is told of a moderator's mute (issue #3609).
  readonly serverMute?: ServerMute['says'];
  readonly tiles: readonly Tile[];
  // The local principal, even if their tile is filtered out.
  readonly viewer?: number;
  readonly liveStreams?: ReadonlySet<number>;
  readonly hidden: number;
  // Whether the call view is shown. While it is not, only a watched stream is drawn.
  readonly open: boolean;
  // The text channel on screen, and how to open the voice channel from the
  // header while another is on screen. Opening never joins voice.
  readonly viewed?: string | null;
  readonly onOpen?: (name: string) => void;
  readonly nameOf?: (principal: number) => string;
  // Mutes someone for the viewer; without it no tile offers to.
  readonly onMute?: SetMuted;
  readonly hideNonVideo?: boolean;
  readonly onHideNonVideo?: () => void;
  // Keep the last camera-off announcement when filtering closed the view.
  readonly keepSaid?: boolean;
}) {
  const narrow = usePhone();
  const [selfHidden, setSelfHidden] = useState(false);
  const [compact, setCompact] = useState(false);
  // The enlarged camera, by its tile's key. A focused stream is the client's
  // (state.focusedShare), not this.
  const [enlarged, setEnlarged] = useState<string | null>(null);
  const [focusTo, setFocusTo] = useState<FocusTo | null>(null);
  // The live region's camera words, and the cameras they were last said from:
  // null while the view is closed, so no camera change is said then, nor on
  // opening. Layout words are independent: a closed phone's Compact and
  // Expand presses are announced too (issue #1498).
  const [said, setSaid] = useState('');
  const [layoutSaid, setLayoutSaid] = useState('');
  const [cameras, setCameras] = useState<Cameras | null>(null);
  const [wasOpen, setWasOpen] = useState(open);

  const hideButton = useRef<HTMLButtonElement>(null);
  const view = useRef<HTMLElement>(null);
  const head = useRef<HTMLDivElement>(null);
  const mainFrame = useRef<HTMLElement>(null);
  const buttons = useRef(new Map<string, HTMLButtonElement>());
  const items = useRef(new Map<string, HTMLLIElement>());

  const shown = !open ? tiles.filter((t) => t.kind === 'share' && t.watched === true && (state.focusedShare === null || state.focusedShare === t.principal)) : selfHidden ? tiles.filter((t) => !t.me || t.kind === 'share') : tiles;
  const focusedStream = shown.find((t) => t.kind === 'share' && t.watched === true && t.principal === state.focusedShare) ?? null;
  const enlargedCamera = enlarged === null ? null : (shown.find((t) => t.kind !== 'share' && keyOf(t) === enlarged && t.camera) ?? null);
  const main = focusedStream ?? enlargedCamera;
  const mainKey = main === null ? null : keyOf(main);
  // The main tile last drawn, to know when it went.
  const [lastMain, setLastMain] = useState<string | null>(mainKey);

  if (wasOpen !== open) {
    setWasOpen(open);
    if (open && said !== '') setSaid('');
  }

  // A stream focused (by Focus, or a phone's Watch or switcher) takes the
  // place of an enlarged camera.
  if (focusedStream !== null && enlarged !== null) setEnlarged(null);

  // Closing the view forgets it all; the next opening starts at the grid. An
  // automatic close after the last camera went keeps that announcement. The
  // focused stream is the client's, and stays: it is what a closed view draws.
  if (!open) {
    if (enlarged !== null) setEnlarged(null);
    if (selfHidden) setSelfHidden(false);
    if (cameras !== null) setCameras(null);
    if (said !== '' && !keepSaid) setSaid('');
  } else {
    const now = camerasOf(tiles);
    if (cameras === null) setCameras(now);
    else if (cameras.key !== now.key) {
      setCameras(now);
      const words = changed(cameras, now);
      if (words !== '') setSaid(words);
    }
    // The enlarged camera went (its camera, its person or the self-view).
    if (enlarged !== null && enlargedCamera === null && focusedStream === null) setEnlarged(null);
  }

  // The main tile went (the camera, its person, the stream or the self-view),
  // not by Back to grid: back to the grid. The live region has said why, for
  // a camera, and the stream's end is VoicePanel's note.
  if (lastMain !== mainKey) {
    setLastMain(mainKey);
    if (open && lastMain !== null && mainKey === null) setFocusTo({ kind: 'gone', key: lastMain });
  }

  // A focus that waits for full screen to end: the browser drops focus as it
  // leaves full screen, so focus moved before then would be lost.
  const afterFull = useRef<(() => void) | null>(null);
  useEffect(() => {
    const onChange = () => {
      const then = afterFull.current;
      if (then === null || document.fullscreenElement) return;
      afterFull.current = null;
      then();
    };
    document.addEventListener('fullscreenchange', onChange);
    return () => {
      document.removeEventListener('fullscreenchange', onChange);
    };
  }, []);

  useEffect(() => {
    if (focusTo === null) return;
    setFocusTo(null);
    if (focusTo.kind === 'main') {
      const target = main?.kind === 'share' ? items.current.get(keyOf(main)) : mainFrame.current;
      target?.focus();
      return;
    }
    if (focusTo.kind === 'tile') {
      (buttonOf(focusTo.key) ?? fallback())?.focus();
      return;
    }
    // Only when focus went with the tile or the share: someone typing
    // elsewhere keeps their place. What is left of the tile takes it (a
    // stream's still card after Stop watching), or else the fallback.
    const at = document.activeElement;
    const lost = at === null || at === document.body || (items.current.get(focusTo.key)?.contains(at) ?? false);
    if (!lost) return;
    const key = focusTo.key;
    const move = () => landing(key)?.focus();
    // The enlarged tile was full screen when it went: it leaves full screen
    // (TileView), and focus moves once it has.
    if (document.fullscreenElement) afterFull.current = move;
    else move();
  }, [focusTo]);

  // A tile or camera control that held focus and went (filtered out, its
  // camera off, its person or stream gone), enlarged or not: focus goes to
  // the fallback unless it already moved elsewhere. Stream controls that
  // change while their tile stays have their own focus handling below.
  const focusedTile = useRef<{ key: string; element: Element } | null>(null);
  useEffect(() => {
    const focused = focusedTile.current;
    if (focused === null || shown.some((t) => keyOf(t) === focused.key && (t.kind === 'share' || focused.element.isConnected))) return;
    focusedTile.current = null;
    const at = document.activeElement;
    if (open && (at === null || at === document.body)) fallback()?.focus();
  }, [shown, open]);

  // Watch opens the player in its tile, and the player's header button,
  // Stop watching, brings back the still card. Both remove the button pressed.
  // Focus that went with it stays in that tile (voice-multi-share.md §7.1):
  // in a stream just watched, its stage when it is the focused one (a phone's
  // Watch focuses it, and Escape then takes it back to the grid) or else its
  // Focus button; in one just let go, its Watch. A focused stream let go is
  // the main tile going, which the focusTo effect has seen to first, to the
  // same place.
  const watchedKey = tiles.filter((t) => t.kind === 'share' && t.watched === true).map(keyOf).join(' ');
  const wasWatched = useRef(watchedKey);
  useEffect(() => {
    const before = new Set(wasWatched.current === '' ? [] : wasWatched.current.split(' '));
    wasWatched.current = watchedKey;
    const now = new Set(watchedKey === '' ? [] : watchedKey.split(' '));
    const at = document.activeElement;
    if (at !== null && at !== document.body) return;
    for (const key of now) {
      if (before.has(key)) continue;
      const item = items.current.get(key);
      if (item === undefined) continue;
      (key === mainKey ? item : (item.querySelector<HTMLElement>('button.call-enlarge') ?? item)).focus();
      return;
    }
    for (const key of before) {
      if (now.has(key)) continue;
      landing(key)?.focus();
      return;
    }
  }, [watchedKey]);

  // The live region's words go after a while, so that what it said last is
  // not read again as if it were new.
  useEffect(() => {
    if (said === '') return;
    const timer = window.setTimeout(() => { setSaid(''); }, saidFor);
    return () => {
      window.clearTimeout(timer);
    };
  }, [said]);
  useEffect(() => {
    if (layoutSaid === '') return;
    const timer = window.setTimeout(() => { setLayoutSaid(''); }, saidFor);
    return () => {
      window.clearTimeout(timer);
    };
  }, [layoutSaid]);

  // The button that enlarges or focuses a tile: a camera's is kept by key; a
  // stream's is in its player (ShareView).
  const buttonOf = (key: string): HTMLButtonElement | null => buttons.current.get(key) ?? items.current.get(key)?.querySelector<HTMLButtonElement>('button.call-enlarge') ?? null;

  // Where focus goes when the tile it was in went: Hide video; without video
  // asked for, which has none, the first control left on the stage (a
  // stream's Watch, say); with none, the view itself. Never the page's body.
  const fallback = (): HTMLElement | null => hideButton.current ?? view.current?.querySelector<HTMLElement>('ul button:not(.call-mute)') ?? view.current;
  // What is left of a tile that lost its place or its player: its enlarge or
  // focus button, else its first control (a still card's Watch), else the
  // fallback. Never Mute for me: a press meant for the view would mute someone.
  const landing = (key: string): HTMLElement | null => {
    const item = items.current.get(key);
    return item?.querySelector<HTMLElement>('button.call-enlarge') ?? item?.querySelector<HTMLElement>('button:not(.call-mute)') ?? fallback();
  };

  // Focusing a watched stream selects it, for the stage and its layer left to
  // adaptive stream;
  // enlarging a camera clears that selection (voice-multi-share.md §7.1,
  // #1509).
  const enlarge = (t: Tile) => {
    if (t.kind === 'share') {
      setEnlarged(null);
      client.focusShare(t.principal);
    } else {
      setEnlarged(keyOf(t));
      client.focusShare(null);
    }
    setFocusTo({ kind: 'main' });
  };
  // Back to grid lets go of whichever is main, the focused stream or the
  // enlarged camera, and says it went by choice: focus returns to its tile.
  const back = () => {
    if (main === null) return;
    const key = keyOf(main);
    if (main.kind === 'share') client.focusShare(null);
    else setEnlarged(null);
    setLastMain(null);
    setFocusTo({ kind: 'tile', key });
  };
  // Escape returns to the grid. Inside full screen the browser's Escape
  // leaves full screen first, and is not taken from it.
  const onKey = (e: KeyEvent) => {
    if (e.key !== 'Escape' || e.defaultPrevented || main === null || Boolean(document.fullscreenElement)) return;
    e.preventDefault();
    back();
  };

  const focus = main !== null;
  const grid = gridOf(shown.length, narrow);
  const listClass = !open ? 'call-pass' : focus ? 'call-grid focus' : `call-grid cols-${String(grid.columns)} rows-${String(grid.rows)}`;
  const singleShare = !compact && shown.length === 1 && shown[0]?.kind === 'share' && shown[0].watched === true;
  const viewClass = [open ? 'call-view' : 'call-stage', compact ? 'compact' : '', singleShare ? 'call-single-share' : ''].filter(Boolean).join(' ');

  // On portrait phones the controls can wrap to several rows at larger text
  // sizes. Use the actual header height to reveal tiles below it, and let the
  // header scroll with the tiles when it would take half of the call or more.
  useLayoutEffect(() => {
    const call = view.current;
    const header = head.current;
    if (!narrow || !open || compact || call === null || header === null) return;

    const measureHeader = () => {
      const height = header.getBoundingClientRect().height;
      call.toggleAttribute('data-scroll-call-head', height * 2 >= call.clientHeight);
      // Set through the CSSOM, which style-src 'self' allows.
      call.style.setProperty('--call-head-height', `${String(height)}px`);
    };
    measureHeader();
    const observer = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(measureHeader);
    observer?.observe(call);
    observer?.observe(header, { box: 'border-box' });
    return () => {
      observer?.disconnect();
      call.removeAttribute('data-scroll-call-head');
      call.style.removeProperty('--call-head-height');
    };
  }, [narrow, open, compact]);

  const revealShare = narrow && open && !compact && !singleShare && focusedStream !== null;
  useLayoutEffect(() => {
    const call = view.current;
    if (!revealShare || mainKey === null || call === null || typeof window.matchMedia !== 'function') return;
    const tile = items.current.get(mainKey);
    const stage = call.parentElement;
    const lobby = stage?.closest('.lobby.phone.view-voice');
    const topGroup = lobby?.querySelector(':scope > .top-group');
    const topbar = topGroup?.querySelector('.topbar');
    const nav = lobby?.querySelector(':scope > .phone-nav');
    if (tile === undefined || !stage?.classList.contains('stage') || !lobby || !topGroup || !topbar || !nav) return;

    const media = window.matchMedia(shortLandscape);
    const setInsets = () => {
      const top = stage.getBoundingClientRect().top - lobby.getBoundingClientRect().top;
      const bottom = nav.getBoundingClientRect().height;
      // Set through the CSSOM, which style-src 'self' allows.
      stage.style.setProperty('--voice-stage-insets', `${String(top + bottom)}px`);
    };
    const observer = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(setInsets);
    const reset = () => {
      if (stage.style.getPropertyValue('--voice-stage-insets') === '') return;
      stage.style.removeProperty('--voice-stage-insets');
      // The head is sticky again. Reset the scroll used to reveal the player.
      call.scrollTop = 0;
    };
    const update = () => {
      observer?.disconnect();
      if (!media.matches) {
        reset();
        return;
      }
      setInsets();
      // The head scrolls with the tiles here (#2769). Bring the player into
      // view inside the call while the page's top bar and nav stay in place.
      call.scrollTop += tile.getBoundingClientRect().top - call.getBoundingClientRect().top - call.clientTop;
      observer?.observe(topGroup, { box: 'border-box' });
      observer?.observe(topbar, { box: 'border-box' });
      observer?.observe(nav, { box: 'border-box' });
    };
    update();
    media.addEventListener('change', update);
    return () => {
      media.removeEventListener('change', update);
      observer?.disconnect();
      reset();
    };
  }, [mainKey, revealShare]);

  const hasSelf = tiles.some((t) => t.kind !== 'share' && t.me);
  const switchable = tiles.filter((t) => t.kind === 'share' && !t.me && liveStreams?.has(t.principal) !== false);
  const sharingNames = tiles.filter((t) => t.kind === 'share').map((t) => t.name);
  const ownSilence = state.viewer ? undefined : voiceSilence(state);
  const tileSilence = (t: Tile) => t.me && !state.viewer ? ownSilence : t.silence;
  const silenced = new Set(tiles.filter((t) => t.serverMuted === true || (tileSilence(t) !== undefined && !t.transmitting)).map((t) => t.principal));
  if (ownSilence !== undefined && viewer !== undefined) silenced.add(viewer);
  const speakerNames = [...state.speaking]
    .filter((principal) => !silenced.has(principal))
    .map((principal) => nameOf?.(principal) ?? tiles.find((t) => t.principal === principal)?.name ?? `Member ${String(principal)}`);
  // The header's context is one line that may be cut short; its title holds
  // all of it.
  const context = [`#${state.channel ?? 'voice'}`, ...(sharingNames.length === 0 ? [] : [`Sharing: ${sharingNames.join(', ')}`]), ...(speakerNames.length === 0 ? [] : [`Speaking: ${speakerNames.join(', ')}`])].join(' · ');
  // Without video asked for, the stage holds stream tiles alone: there is no
  // video to hide and no person to filter.
  const viewing = state.viewing;
  const changeLayout = () => {
    const next = !compact;
    setCompact(next);
    setSaid('');
    setLayoutSaid(next ? 'Call view compact.' : 'Call view expanded.');
  };

  // The phone's switcher shows the focused stream when there are other live
  // streams to choose from.
  const switcher = open && narrow && focusedStream !== null && switchable.length > 1;
  const showCompactPublisher = narrow && compact && !switcher;
  const watchingTitle = focusedStream === null ? '' : `Watching ${focusedStream.name}'s screen`;

  // The other share can end while the switcher has focus and the watched
  // player stays mounted. Read focus before the select leaves the DOM.
  const switcherHadFocus = useRef(false);
  const switcherRef = useCallback((select: HTMLSelectElement | null) => {
    if (select === null) return;
    return () => { switcherHadFocus.current = document.activeElement === select; };
  }, []);
  useLayoutEffect(() => {
    if (switcher || !switcherHadFocus.current) return;
    switcherHadFocus.current = false;
    if (open && (document.activeElement === document.body || document.activeElement === null)) {
      view.current?.querySelector<HTMLElement>('.call-controls > button')?.focus();
    }
  }, [open, switcher]);

  return (
    <section ref={view} tabIndex={open ? -1 : undefined} aria-label={open ? 'Video call' : undefined} className={viewClass} onKeyDown={open ? onKey : undefined}>
      {/* The layout toggle is the header's wherever the header is drawn: in
          the open view, and in a phone's compact strip under Chat and
          Channels. A phone's expanded stage there is the stream alone, and
          its log keeps its room (issue #1028), so Compact is offered in the
          Voice view's header. Only a closed stage outside the phone layout,
          which has no header, puts the toggle in the player. */}
      {open || (narrow && compact) ? (
        <div ref={head} className="call-head">
          <div className="call-heading">
            <p className="call-title">
              <Glyph name="camera" />
              Video
              {/* On a phone the switcher or player below names the stream;
                  the title row keeps its room for the channel
                  (issues #2198, #2710). */}
              {main === null || (narrow && main.kind === 'share') ? null : <span className="call-state" title={main.kind === 'share' ? watchingTitle : enlargedWords(main)}>{main.kind === 'share' ? watchingTitle : enlargedWords(main)}</span>}
            </p>
            <p className="call-context" title={context}>
              <span className="call-channel">
                {state.channel !== null && state.channel !== viewed && onOpen !== undefined ? (
                  <button type="button" onClick={() => { onOpen(state.channel as string); }}><span>#{state.channel}</span></button>
                ) : <>#{state.channel ?? 'voice'}</>}
              </span>
              {sharingNames.length === 0 ? null : <>{' '}<span>Sharing: {sharingNames.join(', ')}</span></>}
              {speakerNames.length === 0 ? null : <>{' '}<span>Speaking: {speakerNames.join(', ')}</span></>}
            </p>
            {compact ? <VoiceStatus state={state} showPhase server={serverMute} /> : null}
          </div>
          <div className="call-controls">
            {!compact && main !== null ? <button type="button" onClick={back}>Back to grid</button> : null}
            {!compact && viewing ? <button type="button" aria-pressed={hideNonVideo} onClick={onHideNonVideo}>Hide non-video participants</button> : null}
            {!compact && hasSelf ? <button type="button" aria-pressed={selfHidden} onClick={() => { setSelfHidden(!selfHidden); }}>{selfHidden ? 'Show self-view' : 'Hide self-view'}</button> : null}
            {!compact && viewing ? <button ref={hideButton} type="button" onClick={() => { client.viewVideo(false); }}>Hide video</button> : null}
            <button type="button" className="call-layout" aria-pressed={compact} onClick={changeLayout}>{compact ? 'Expand' : 'Compact'}</button>
          </div>
        </div>
      ) : null}
      {open || said !== '' || layoutSaid !== '' ? <p role="status" className="vh">{said === '' ? layoutSaid : said}</p> : null}
      {/* The phone's switcher is the Voice view's: under Chat and Channels
          the stage holds the focused stream alone, and the log keeps its
          room (issue #1028). */}
      {switcher ? (
        <label className="call-stream-switcher">
          <span className="call-state" title={watchingTitle}>{watchingTitle}</span>
          <select ref={switcherRef} aria-label={watchingTitle} value={focusedStream.principal} onChange={(e) => {
            client.switchStream(Number(e.target.value));
          }}>
            {liveStreams?.has(focusedStream.principal) === false ? <option value={focusedStream.principal} disabled>{focusedStream.name} (reconnecting)</option> : null}
            {switchable.map((t) => <option key={t.principal} value={t.principal}>{t.principalKind === 'agent' ? `${t.name} [agent]` : t.name}</option>)}
          </select>
        </label>
      ) : null}
      <ul className={listClass} role={open ? undefined : 'none'}>
        {shown.map((t) => {
          const key = keyOf(t);
          const isMain = main !== null && keyOf(main) === key;
          const silence = tileSilence(t);
          const speaking = !silenced.has(t.principal) && state.speaking.has(t.principal);
          return (
            <li
              key={key}
              role={open ? undefined : 'none'}
              tabIndex={isMain ? -1 : undefined}
              onFocus={(e) => { focusedTile.current = { key, element: e.target }; }}
              ref={(el) => { if (el === null) items.current.delete(key); else items.current.set(key, el); }}
              className={[t.kind === 'share' ? 'call-share' : 'call-tile', main === null ? (focus ? 'in-strip' : '') : isMain ? 'main' : 'in-strip', t.kind !== 'share' && speaking ? 'speaking' : ''].filter((c) => c !== '').join(' ')}
            >
              {/* Focus belongs to the open call view. In Chat the share is
                  already the stage's only picture. */}
              {t.kind === 'share' && t.render !== undefined ? t.render(open ? () => { enlarge(t); } : undefined, compact, !open && isMain && !narrow ? changeLayout : undefined, showCompactPublisher) : (
                <TileView
                  client={client}
                  tile={t}
                  sharing={liveStreams?.has(t.principal) === true}
                  arrived={t.me || state.cameraTracks.has(t.principal)}
                  silence={silence}
                  speaking={speaking}
                  muted={!t.me && mutedForYou(state.volumes.get(t.principal))}
                  onMute={t.me ? undefined : onMute}
                  main={isMain}
                  compact={compact}
                  frameRef={isMain ? mainFrame : null}
                  onEnlarge={() => { enlarge(t); }}
                  buttonRef={(el) => { if (el === null) buttons.current.delete(key); else buttons.current.set(key, el); }}
                />
              )}
            </li>
          );
        })}
      </ul>
      {open && shown.length === 0 ? <p className="hint">{selfHidden ? 'Your self-view is hidden.' : 'Nobody has a camera on.'}</p> : null}
      {open && hidden > 0 ? <p className="hint">{`${String(hidden)} more ${hidden === 1 ? 'camera is' : 'cameras are'} on and not shown here.`}</p> : null}
    </section>
  );
}

// TileView is one person's tile: their camera (the person's own from the
// local track, mirrored; anyone else's received only while it is claimed and
// this view is open), or their initial and "Camera off". The same element
// whether the tile is in the grid, enlarged or in the strip, so its video is
// never started again by a change of place, nor taken out of picture-in-picture.
function TileView({ client, tile, sharing, arrived, silence, speaking, muted, onMute, main, compact, frameRef, onEnlarge, buttonRef }: {
  readonly client: VoiceClient;
  readonly tile: Tile;
  readonly sharing: boolean;
  readonly arrived: boolean;
  readonly silence: Silence | undefined;
  readonly speaking: boolean;
  // Whether the viewer muted them, and how to change it.
  readonly muted: boolean;
  readonly onMute: SetMuted | undefined;
  readonly main: boolean;
  readonly compact: boolean;
  readonly frameRef: RefObject<HTMLElement | null> | null;
  readonly onEnlarge: () => void;
  readonly buttonRef: (el: HTMLButtonElement | null) => void;
}) {
  const video = useRef<HTMLVideoElement>(null);
  const frame = useRef<HTMLElement>(null);
  const on = tile.camera;
  const { me, principal } = tile;
  // Someone else's camera alone may pop out; its element is there only while
  // the camera is on (usePictureInPicture closes PiP when it goes).
  const pip = usePictureInPicture(video, on && !me);
  useEffect(() => {
    if (!on) return;
    if (me) {
      client.attachSelf(video.current);
      return () => { client.attachSelf(null); };
    }
    client.attachCamera(principal, video.current);
    return () => { client.attachCamera(principal, null); };
  }, [client, on, me, principal]);

  // Leaving full screen, the browser drops focus, and Leave full screen goes
  // with whatever focus it had: it comes back to Full screen, so that the next
  // Escape is the view's, and returns to the grid.
  const fullButton = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    if (!main) return;
    const el = frame.current;
    let full = false;
    const onChange = () => {
      if (document.fullscreenElement === frame.current && frame.current !== null) {
        full = true;
        return;
      }
      if (!full) return;
      full = false;
      const at = document.activeElement;
      if (at === null || at === document.body || at.closest('.leave-fullscreen') !== null) fullButton.current?.focus();
    };
    document.addEventListener('fullscreenchange', onChange);
    return () => {
      document.removeEventListener('fullscreenchange', onChange);
      // No longer enlarged (its camera went, or its person) while full
      // screen: the browser would go on showing it. It leaves full screen.
      if (el !== null && document.fullscreenElement === el) void document.exitFullscreen().catch(() => undefined);
    };
  }, [main]);

  const fullscreen = () => {
    void fullscreenVideo(frame.current, video.current);
  };

  // Pop out is offered once the picture is there (or while it is out,
  // through a reconnect that lost the track), so never over "Waiting for the
  // picture"; a compact strip's tile has none.
  const offered = on && !me && !compact && pip.supported && (arrived || pip.active);
  const popOut = (className: string | undefined, text: string) => (offered ? (
    <button type="button" className={className} aria-pressed={pip.active} title={pip.active ? returnName(tile) : popOutName(tile)} onClick={() => { void pip.toggle(); }}>
      <Glyph name="external" />
      <span className={text}>{pip.active ? returnName(tile) : popOutName(tile)}</span>
    </button>
  ) : null);

  const setFrame = (el: HTMLElement | null) => {
    frame.current = el;
    if (frameRef !== null) frameRef.current = el;
  };
  const name = main ? enlargedWords(tile) : tile.name;
  const states = [...(sharing ? [sharingLabel] : []), ...(tile.serverMuted === true ? [mutedByModerator] : []), ...(muted ? [mutedByYou] : [])];
  const mute = onMute === undefined || compact ? null : (
    <button type="button" className={main ? undefined : 'call-mute'} aria-label={muteName(tile.name, muted)} title={main ? undefined : muteWords(muted)} onClick={() => { onMute(principal, !muted); }}>
      <Glyph name={muted ? 'speakerOff' : 'speaker'} />
      {main ? <span className="label">{muteWords(muted)}</span> : null}
    </button>
  );

  return (
    <>
      <figure ref={setFrame} className={on ? 'call-frame' : 'call-frame off'} tabIndex={main ? -1 : undefined} aria-label={states.length > 0 ? [name, ...states].join(', ') : main ? name : undefined}>
        {on ? <video ref={video} className={me ? 'mirrored' : undefined} aria-label={me ? 'Your camera' : `${tile.name}'s camera`} muted playsInline autoPlay /> : <CameraOff principal={me ? 0 : principal} name={tile.name} />}
        {on && !arrived ? <p className="hint call-waiting">Waiting for the picture</p> : null}
        <figcaption className={sharing ? 'call-name live-name' : 'call-name'}>
          <span className="call-person-name">{tile.name}</span>
          {sharing ? <LiveBadge named /> : null}
          <AgentVoiceMark kind={tile.principalKind} />
          {muted ? <span className="call-muted" title="Muted by you"><Glyph name="speakerOff" /><span className="words">{mutedByYou}</span></span> : null}
        </figcaption>
        {speaking ? <span className="call-speaking">speaking</span> : null}
        {/* A moderator's mute has the corner, as a shield with its words, the
            short ones beside the avatar of a narrower tile, and where a tile
            has no room for those the shield alone. Their own
            mute or deafen is then under it. */}
        {tile.serverMuted === true ? <span className="call-server-muted" title={mutedByModeratorTitle}><ServerMuted decorative /><span className="words" aria-hidden="true">{mutedByModerator}</span><span className="words short" aria-hidden="true">{mutedByModeratorShort}</span></span> : null}
        {silence === undefined ? null : <VoiceSilence silence={silence} />}
        {on && !main ? <button ref={buttonRef} type="button" className="call-enlarge" aria-label={enlargeName(tile)} onClick={onEnlarge} /> : null}
        {/* After the enlarge button, which covers the tile, so it is drawn
            over it and comes after it by Tab. */}
        {main ? null : popOut('call-pip', 'vh')}
        {main ? null : mute}
        {main ? <LeaveFullScreen frame={frame} /> : null}
      </figure>
      {main ? <div className="call-tile-controls"><button ref={fullButton} type="button" onClick={fullscreen}><Glyph name="fullscreen" /><span className="label">Full screen</span></button>{popOut(undefined, 'label')}{mute}</div> : null}
      {pip.failed && on && !me ? <p role="status" className="hint">Picture-in-picture could not open. Try again when the picture is playing.</p> : null}
    </>
  );
}

function CameraOff({ principal, name }: { readonly principal: number; readonly name: string }) {
  return <div className="call-off"><Avatar id={principal} name={name} /><span>Camera off</span></div>;
}
