import { createContext, useContext, useEffect, useState } from 'react';
import type { NativeVoiceView } from './platform/desktop/bridge';
import type { Phase } from './voice/connection';

// The voice section reports its phase so the lobby can label voice
// and decide when to show the compact strip under Chat and Channels.
export const VoicePhase = createContext<(phase: Phase) => void>(() => undefined);

export function useReportVoicePhase(phase: Phase): void {
  const report = useContext(VoicePhase);
  useEffect(() => {
    report(phase);
  }, [phase, report]);
  useEffect(() => () => {
    report('idle');
  }, [report]);
}

// The voice section also reports whether a share is being watched. A watched
// share fills the call workspace's stage, which then needs every row the
// window has, so the promotional banner gives way while one is open. Joining
// and leaving voice do not change it (issue #3127).
export const VoiceWatching = createContext<(watching: boolean) => void>(() => undefined);

export function useReportVoiceWatching(watching: boolean): void {
  const report = useContext(VoiceWatching);
  useEffect(() => {
    report(watching);
  }, [watching, report]);
  useEffect(() => () => {
    report(false);
  }, [report]);
}

export const voicePhaseLabel: Readonly<Record<Phase, string>> = {
  idle: 'Not in voice',
  connecting: 'Connecting',
  connected: 'Connected',
  reconnecting: 'Reconnecting',
  unavailable: 'Voice unavailable',
  stopped: 'Voice stopped',
};

export function voiceStripLabel(phase: Phase): string {
  return phase === 'connected' ? 'In voice' : voicePhaseLabel[phase];
}

export function phoneVoiceLabel(phase: Phase): string {
  if (phase === 'connecting') return 'Voice connecting';
  if (phase === 'reconnecting') return 'Voice reconnecting';
  return voiceStripLabel(phase);
}

export function nativePhoneVoiceLabel(view: NativeVoiceView): string {
  const phase = view.status === 'running' ? view.helper?.phase ?? 'starting' : view.status;
  switch (phase) {
    case 'starting':
      return phoneVoiceLabel('connecting');
    case 'stopping':
      return 'Leaving voice';
    case 'failed':
    case 'lost':
      return phoneVoiceLabel('unavailable');
    case 'ended':
      return phoneVoiceLabel('stopped');
    default:
      return phoneVoiceLabel(phase);
  }
}

// Whether the voice section draws the private microphone test. On a phone the
// section is hidden outside the Voice view (and the strip only while in voice),
// so a test left running there would capture with no indicator and no Stop. The
// lobby says no outside the Voice view: the test is unmounted, and its cleanup
// (the same as Stop's) releases the microphone. It is a private check, not call
// capture, so nothing about voice changes. True everywhere else.
export const MicTestShown = createContext(true);

// Whether the voice section is the phone's strip under Chat and Channels, and
// if so the way to the Voice view (issue #1028). In voice, the strip is one
// row of controls: where voice is (a button to the Voice view), Hold to
// talk, the mode toggle, Mute and Leave voice. The roster and other
// controls are in the Voice view.
// Null in the Voice view and at 700 px and wider, where the section is whole.
export const VoiceStrip = createContext<(() => void) | null>(null);

// Whether the channel list is beside the voice section (issue #3365): at
// 700 px and wider it is, and its occupant rows under each voice channel are
// who is in voice, so the section shows no roster of its own. On a phone the
// list is a view of its own, and the Voice view keeps its roster. False where
// no lobby says (a section on its own, as in its tests): it has its roster.
export const RosterInList = createContext(false);

// The voice section's Voice options as a bottom sheet is modal (issue #2189):
// it reports when it is open, so the lobby makes what it covers inert beside
// its own modals (Settings, re-authentication), as one owner of every inert.
// Blocked is the lobby saying a higher modal, re-authentication, is up: the
// sheet closes and stays closed. Behind is the lobby saying Settings or
// re-authentication is up over the sheet: while it is, the sheet is inert and
// holds no focus; when it goes, the sheet takes focus back.
export interface VoiceSheetLink {
  readonly report: (open: boolean) => void;
  readonly blocked: boolean;
  readonly behind: boolean;
}
export const VoiceSheet = createContext<VoiceSheetLink>({ report: () => undefined, blocked: false, behind: false });

// Opens the conversation from somewhere in the channels column that opened a
// channel itself (the directory's Join, issue #991): on a phone, back to Chat
// with focus on the heading, as choosing a channel in the list does; elsewhere
// nothing, since the conversation is already beside the list.
export const ShowChat = createContext<() => void>(() => undefined);

// The phone layout (issue #929): below this width the lobby shows one of
// three views at a time, with a bottom navigation. The same width is in
// app.css; at and above it nothing here applies.
const phone = '(max-width: 699px)';

// The views of the phone layout. Chat is the open channel's conversation,
// Channels the list of channels, Voice the voice section given the page.
export type PhoneView = 'chat' | 'channels' | 'voice';

export const phoneViews: readonly { readonly view: PhoneView; readonly label: string }[] = [
  { view: 'chat', label: 'Chat' },
  { view: 'channels', label: 'Channels' },
  { view: 'voice', label: 'Voice' },
];

// What "a phone" means for the camera's two rules (design §8, §7.5; ADR-015
// O9 and O11), wider than the layout: the narrow window, and a touch-only
// device however wide it is held (a phone in landscape, a tablet). A narrow
// desktop window counts too, which is conservative and harmless. It is read
// at the moment it matters (when a capture starts, and when the page is
// hidden), never followed: a later resize recaptures nothing.
const phoneCamera = `${phone}, (pointer: coarse) and (hover: none)`;

// onPhoneCamera: whether the camera rules for a phone apply now. False where
// there is no matchMedia (jsdom), as usePhone is.
export function onPhoneCamera(): boolean {
  return typeof window.matchMedia === 'function' && window.matchMedia(phoneCamera).matches;
}

// pageHiddenOnPhone: whether the page is hidden and the phone rules apply:
// the moment the camera, and the camera test, stop (O9).
export function pageHiddenOnPhone(): boolean {
  return document.visibilityState === 'hidden' && onPhoneCamera();
}

function isPhone(): boolean {
  return typeof window.matchMedia === 'function' && window.matchMedia(phone).matches;
}

// usePhone follows the window across the breakpoint. Classes follow it, and
// the watched header reflows with the layout. The player, call and share stay
// mounted, so they carry on through a rotation or a resize. Where there is no
// matchMedia (jsdom) it is false, and the lobby is the wide one.
export function usePhone(): boolean {
  const [now, setNow] = useState(isPhone);
  useEffect(() => {
    if (typeof window.matchMedia !== 'function') return;
    const query = window.matchMedia(phone);
    const change = () => {
      setNow(query.matches);
    };
    query.addEventListener('change', change);
    return () => {
      query.removeEventListener('change', change);
    };
  }, []);
  return now;
}

// roomForBanner is the window height from which a promotional banner may take a
// row (issue #3127). It does not follow voice, so joining or leaving moves
// nothing; below it the banner is not drawn, and a call's stage and the log
// keep their room in a short window.
const roomForBanner = '(min-height: 761px)';

// useRoomForBanner follows the window across that height. Where there is no
// matchMedia (jsdom) it is true.
export function useRoomForBanner(): boolean {
  const [now, setNow] = useState(() => typeof window.matchMedia !== 'function' || window.matchMedia(roomForBanner).matches);
  useEffect(() => {
    if (typeof window.matchMedia !== 'function') return;
    const query = window.matchMedia(roomForBanner);
    const change = () => {
      setNow(query.matches);
    };
    query.addEventListener('change', change);
    return () => {
      query.removeEventListener('change', change);
    };
  }, []);
  return now;
}

// useCoarsePointer: whether the main pointer is coarse (a finger), read once
// when the component mounts; where there is no matchMedia (jsdom) it is false.
// Used for words that name a keyboard key, which a touch screen has none of.
export function useCoarsePointer(): boolean {
  const [coarse] = useState(() => typeof window.matchMedia === 'function' && window.matchMedia('(pointer: coarse)').matches);
  return coarse;
}

// useAppHeight keeps --app-height, on the root element, at the height of the
// visual viewport while the phone layout is on. Browsers that resize the layout
// viewport for the on-screen keyboard (the viewport meta asks for it) need
// nothing more; one that only shrinks the visual viewport (iOS Safari) would
// otherwise leave the composer and the strip under the keyboard. Set through
// the CSSOM, which the page's style-src 'self' allows; the stylesheet falls
// back to 100dvh without it.
export function useAppHeight(on: boolean): void {
  useEffect(() => {
    // Absent in older browsers, and in jsdom.
    if (!on || !('visualViewport' in window)) return;
    const viewport = window.visualViewport;
    if (viewport === null) return;
    const root = document.documentElement;
    // Pinch zoom shrinks the visual viewport in CSS pixels (at 2x it is half the
    // layout viewport) without the layout viewport changing: the height is
    // scaled back, so a zoomed page keeps its layout and the keyboard (which
    // shrinks the viewport at whatever scale) still shortens it. Skipping the
    // update while zoomed would instead leave a stale keyboard height.
    const set = () => {
      root.style.setProperty('--app-height', `${String(Math.round(viewport.height * viewport.scale))}px`);
    };
    set();
    viewport.addEventListener('resize', set);
    return () => {
      viewport.removeEventListener('resize', set);
      root.style.removeProperty('--app-height');
    };
  }, [on]);
}
