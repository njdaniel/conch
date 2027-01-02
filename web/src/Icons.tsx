// The few icons the page draws, as inline SVG: no icon font or library, and
// no style attribute (the CSP allows none). Each is decoration beside words a
// screen reader reads, so it is hidden from them.
import type { ReactNode } from 'react';
import { rejectAvatar, useAvatar } from './useAvatar';

function Icon({ children }: { readonly children: ReactNode }) {
  return (
    <svg className="icon" viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" focusable="false">
      {children}
    </svg>
  );
}

const paths = {
  settings: (
    <>
      <circle cx="12" cy="12" r="3" />
      <path d="M19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 0 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 0 0 0-1.5-1H3a2 2 0 0 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 0 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 0 0 1.5 1H21a2 2 0 0 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z" />
    </>
  ),
  members: (
    <>
      <circle cx="9" cy="8" r="3.5" />
      <path d="M2.5 20a6.5 6.5 0 0 1 13 0M16 4.5a3.5 3.5 0 0 1 0 7M21.5 20a6.5 6.5 0 0 0-4-6" />
    </>
  ),
  invite: (
    <>
      <circle cx="9" cy="8" r="3.5" />
      <path d="M2.5 20a6.5 6.5 0 0 1 13 0M19 8v6M16 11h6" />
    </>
  ),
  mic: (
    <>
      <rect x="9" y="3" width="6" height="11" rx="3" />
      <path d="M5 11a7 7 0 0 0 14 0M12 18v3" />
    </>
  ),
  wave: <path d="M3 12h2M7 8v8M11 4v16M15 8v8M19 10v4M21 12h0" />,
  micOff: (
    <>
      <path d="M15 10V6a3 3 0 0 0-5.7-1.3M9 9v2a3 3 0 0 0 5 2.2M5 11a7 7 0 0 0 11.2 5.6M19 11a7 7 0 0 1-.6 2.8M12 18v3M3 3l18 18" />
    </>
  ),
  // A moderator's mute (issue #3609): a filled shield with the microphone cut
  // out of it, so its shape is neither the crossed microphone of somebody's
  // own mute nor the crossed speaker of Mute for me.
  shieldMic: (
    <path
      fill="currentColor"
      stroke="none"
      fillRule="evenodd"
      d="M12 2l8.5 3v6.5c0 5-3.4 8.6-8.5 10.5-5.1-1.9-8.5-5.5-8.5-10.5V5zM12 5.2a2.2 2.2 0 0 0-2.2 2.2v3.2a2.2 2.2 0 0 0 4.4 0V7.4A2.2 2.2 0 0 0 12 5.2zM7.3 10.6a4.7 4.7 0 0 0 3.9 4.7V18h1.6v-2.7a4.7 4.7 0 0 0 3.9-4.7h-1.5a3.2 3.2 0 0 1-6.4 0z"
    />
  ),
  headphones:<path d="M4 17v-4a8 8 0 0 1 16 0v4M4 15h3v6H5a1 1 0 0 1-1-1zM20 15h-3v6h2a1 1 0 0 0 1-1z" />,
  headphonesOff: <path d="M4 17v-4c0-1.4.4-2.7 1-3.8M8.1 6a8 8 0 0 1 11.9 7v4m0-2h-3M4 15h3v6H5a1 1 0 0 1-1-1zm13 5v1h1M3 3l18 18" />,
  screen: (
    <>
      <rect x="3" y="4" width="18" height="12" rx="2" />
      <path d="M8 20h8M12 16v4" />
    </>
  ),
  eye: (
    <>
      <path d="M2 12s3.6-6.5 10-6.5S22 12 22 12s-3.6 6.5-10 6.5S2 12 2 12z" />
      <circle cx="12" cy="12" r="3" />
    </>
  ),
  eyeOff: (
    <>
      <path d="M2 12s3.6-6.5 10-6.5S22 12 22 12s-3.6 6.5-10 6.5S2 12 2 12z" />
      <circle cx="12" cy="12" r="3" />
      <path d="M4 20 20 4" />
    </>
  ),
  screenStop: (
    <>
      <rect x="3" y="4" width="18" height="12" rx="2" />
      <path d="M8 20h8M12 16v4M9.5 7.5l5 5M14.5 7.5l-5 5" />
    </>
  ),
  camera: (
    <>
      <rect x="3" y="6" width="13" height="12" rx="2" />
      <path d="m16 10 5-3v10l-5-3" />
    </>
  ),
  leave: <path d="M3 15.5c5-4.7 13-4.7 18 0l-2.3 2.3-3.2-1.6v-2.5a9 9 0 0 0-7 0v2.5l-3.2 1.6z" />,
  call: <path d="m7 3 3 4-2 2a13 13 0 0 0 7 7l2-2 4 3v2a2 2 0 0 1-2 2A18 18 0 0 1 3 5a2 2 0 0 1 2-2z" />,
  search: <><circle cx="10.5" cy="10.5" r="5.5" /><path d="m15 15 5 5" /></>,
  chevronDown: <path d="m6 9 6 6 6-6" />,
  chevronUp: <path d="m6 15 6-6 6 6" />,
  speaker: <path d="M4 9h4l5-4v14l-5-4H4zM16.5 8.5a5 5 0 0 1 0 7" />,
  speakerOff: <path d="M4 9h4l5-4v14l-5-4H4zM17 9.5l5 5M22 9.5l-5 5" />,
  send:<path d="M4 12 20 4l-4 16-4-7zM12 13l8-9" />,
  image: (
    <>
      <rect x="3" y="4" width="18" height="16" rx="2" />
      <circle cx="8" cy="9" r="1.5" />
      <path d="m3 17 5-5 4 4 3-3 6 6" />
    </>
  ),
  smile: (
    <>
      <circle cx="12" cy="12" r="9" />
      <path d="M8.5 14.5a4.5 4.5 0 0 0 7 0M9 9.5h.01M15 9.5h.01" />
    </>
  ),
  info: (
    <>
      <circle cx="12" cy="12" r="9" />
      <path d="M12 11v5.5M12 7.5h.01" />
    </>
  ),
  close: <path d="M6 6l12 12M18 6 6 18" />,
  bell: <path d="M18 8a6 6 0 0 0-12 0c0 7-3 7-3 9h18c0-2-3-2-3-9M10 21h4" />,
  fullscreen: <path d="M4 9V4h5M20 9V4h-5M4 15v5h5M20 15v5h-5" />,
  options: <path d="M4 7h10M18 7h2M4 17h2M10 17h10M14 5v4M8 15v4" />,
  // A crossed bell: a muted channel (issue #1831).
  bellOff: <path d="M8.7 3.7A6 6 0 0 1 18 9c0 3 .6 5 1.3 6.3M6.3 6.3A6 6 0 0 0 6 9c0 5-2 7-2 7h12M10.3 20a2 2 0 0 0 3.4 0M3 3l18 18" />,
  lock: (
    <>
      <rect x="5" y="11" width="14" height="10" rx="2" />
      <path d="M8 11V8a4 4 0 0 1 8 0v3" />
    </>
  ),
  chat: <path d="M4 5h16v11H9.5L5 20v-4H4z" />,
  channels: <path d="M9.5 4 7.5 20M16.5 4l-2 16M4 9h16M4 15h16" />,
  external: (
    <>
      <path d="M14 4h6v6M20 4l-9 9" />
      <path d="M18 13v6a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h6" />
    </>
  ),
} as const;

export type IconName = keyof typeof paths;

export function Glyph({ name }: { readonly name: IconName }) {
  return <Icon>{paths[name]}</Icon>;
}

// The mark of a private channel (issue #991, Nick's decision of 2026-11-01): a
// lock before its name, with "Private" for a screen reader, so it says
// "Private, <name>". It is drawn from a channel's visibility alone, never from
// how many are in it; a public channel has none.
export function PrivateMark() {
  return (
    <span className="private-mark">
      <Glyph name="lock" />
      <span className="vh">Private</span>
    </span>
  );
}

// A person's picture or initial in a coloured circle. CSS reads the initial
// from data-initial, including on the element positioned below the agent
// marker. Screen readers read the name beside the avatar. A place that has a
// principal's id and not their picture draws a Face (pictures.tsx).
export function Avatar({ id, name, avatar, agent = false, behind = false }: { readonly id: number; readonly name: string; readonly avatar?: string | null; readonly agent?: boolean; readonly behind?: boolean }) {
  const url = useAvatar(id, avatar, behind);
  const initial = Array.from(name.trim())[0]?.toUpperCase() ?? '?';
  return (
    <span className={`avatar hue-${String(Math.abs(id) % 6)}${agent ? ' agent-avatar' : ''}`} data-initial={url === null ? initial : undefined} aria-hidden="true">
      {url !== null && avatar ? <img src={url} alt="" onError={() => { rejectAvatar(id, avatar, url); }} /> : null}
      {agent && url === null ? <span className="agent-avatar-initial" data-initial={initial} /> : null}
      {agent ? <span className="agent-avatar-marker" /> : null}
    </span>
  );
}
