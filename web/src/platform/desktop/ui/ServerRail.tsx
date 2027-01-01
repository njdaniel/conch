// The server rail (issue #2725, epic #2723): an always-visible column at the
// left edge of the desktop window, one entry per saved server in the order
// main keeps them, then Add a server and Manage servers. Desktop only: the
// browser stays one server per origin.
//
// Each entry is the label's initial in a square, named "<label> — <account>"
// (UX-01); the active one is marked by a bar and aria-current="page". The rail
// can show names and accounts as text (a preference of this computer, kept by
// main's settings) in a window at least 1200px wide; collapsed, a card beside the entry shows them on hover or
// focus. Each entry says its sign-in state in words (ProfileView.signIn, UX-22)
// and the active one the lobby's connection (UX-05).
//
// A server not in force can carry badges (issue #2727), from main's poll:
// a dot for new messages and, apart from it and shaped unlike it, a count of
// the decisions waiting (drawn up to 9+). Each has its words as its name and
// tooltip, and the entry's description says them too, so neither relies on
// colour (UX-22, WCAG 1.4.1). The entry in force has none: its own client
// shows its counts. There is no mention count.
//
// Keys (UX-21): Ctrl+1 … Ctrl+9 (Cmd on macOS) switch to entries 1–9,
// Ctrl+Shift+↑/↓ to the previous or next one; inside the rail ↑/↓, Home and
// End move focus and Enter switches. None of them fire in a text field, while
// composing, on a held key's repeats, behind a modal or while a dialog or an
// alertdialog is open; ChannelNav's keys
// (Alt+↑/↓, Alt+Shift+↑/↓, Ctrl+K) are left alone.
//
// Its Inbox opens one view of what waits on every saved server (issue #3037,
// ./Inbox).
//
// Every switch is the existing profileSwitch call, with main's own checks:
// the rail has no IPC of its own. It sees display metadata only.
import { useEffect, useId, useLayoutEffect, useRef, useState, type KeyboardEvent } from 'react';

import { usePageModal } from '../../../pageModal';
import { connectionLabel, usePublishedConnection, type ConnectionState } from '../../../state/connection';
import { isTyping } from '../../../voice/keys';
import { bridge, settingsBridge } from '../access';
import type { ProfileSwitchRefusal, ProfileView, ProfilesView } from '../bridge';
import { decisionsBadge, decisionsWaiting, rail, railInitial, railName, signInWords } from './text';
import './rail.css';

interface Props {
  readonly view: ProfilesView;
  // Whether the Manage servers panel is open.
  readonly manageOpen: boolean;
  // Opens the panel at its add form.
  readonly onAdd: () => void;
  // Opens or closes the panel.
  readonly onManage: () => void;
  // Main refused the switch: the sign-in in force is an operator's for this
  // window only (issue #2724), or a call is live (issue #2726). The person is
  // asked before it is tried again.
  readonly onRefused: (target: string, refusal: ProfileSwitchRefusal) => void;
  // Whether the inbox is open, and the button that opens or closes it
  // (issue #3037). Absent: no Inbox button.
  readonly inboxOpen?: boolean;
  readonly onInbox?: () => void;
}

function isMac(): boolean {
  return typeof navigator !== 'undefined' && /mac|iphone|ipad/i.test(navigator.platform);
}

// Whether a dialog is open: the keys leave the page alone then (as
// ChannelNav's do). An alertdialog counts: OperatorLeave's confirmation is
// one, and a switch from behind it would spend the switch allowance its
// Confirm then needs.
function dialogOpen(): boolean {
  return [...document.querySelectorAll('[role="dialog"], [role="alertdialog"], [aria-modal="true"], dialog[open]')].some((el) => el.closest('[hidden], [inert]') === null);
}

// The entry's state, in words. The active entry leads with the lobby's
// connection; on the sign-in form that is Signed out, and only a paused or
// unreachable server says more.
export function railState(profile: ProfileView, connection: ConnectionState | null, switching: boolean): string {
  if (switching) return rail.switching;
  const words = signInWords[profile.signIn];
  if (!profile.active) {
    // A server not in force: what its badge poll found, then its sign-in.
    if (profile.signIn === 'unreachable') return rail.unreachable;
    const badges = railBadgeWords(profile);
    return badges.length === 0 ? words : `${badges.join(' · ')} · ${words}`;
  }
  if (connection === null) return words;
  if (connection === 'signedOut') {
    return profile.signIn === 'paused' || profile.signIn === 'unreachable' ? `${connectionLabel(connection)} · ${words}` : connectionLabel(connection);
  }
  return `${connectionLabel(connection)} · ${words}`;
}

// The words of an inactive entry's badges, in the order they are drawn.
export function railBadgeWords(profile: ProfileView): string[] {
  const badges = profile.active ? undefined : profile.badges;
  if (badges === undefined) return [];
  const words: string[] = [];
  if (badges.unread) words.push(rail.newMessages);
  if (badges.decisions > 0) words.push(decisionsWaiting(badges.decisions));
  return words;
}

// Names are shown only in a window at least this wide; narrower, the rail is
// drawn collapsed whatever the preference says, and its toggle is hidden, so
// the client keeps the width its own layout is tested at (the composer's
// controls, the voice dock). The preference is kept and applies again once
// the window is wide enough. The client's own breakpoint is 1199px (app.css).
const roomyWidth = '(min-width: 1200px)';

function isRoomy(): boolean {
  return typeof window.matchMedia !== 'function' || window.matchMedia(roomyWidth).matches;
}

// useRoomy follows the window across roomyWidth, as Lobby's useWide does.
function useRoomy(): boolean {
  const [roomy, setRoomy] = useState(isRoomy);
  useEffect(() => {
    if (typeof window.matchMedia !== 'function') return;
    const query = window.matchMedia(roomyWidth);
    const change = () => {
      setRoomy(query.matches);
    };
    query.addEventListener('change', change);
    return () => {
      query.removeEventListener('change', change);
    };
  }, []);
  return roomy;
}

export function ServerRail({ view, manageOpen, onAdd, onManage, onRefused, inboxOpen = false, onInbox }: Props) {
  const { profiles } = view;
  // The preference; what is drawn is `expanded`, below.
  const [keptExpanded, setExpanded] = useState(false);
  const roomy = useRoomy();
  const expanded = keptExpanded && roomy;
  const [switching, setSwitching] = useState<string | null>(null);
  const [focusAt, setFocusAt] = useState(() => Math.max(0, profiles.findIndex((p) => p.active)));
  const [peek, setPeek] = useState<string | null>(null);
  const entries = useRef<(HTMLButtonElement | null)[]>([]);
  const card = useRef<HTMLDivElement>(null);
  // A switch in flight, for the key listener, which is added once.
  const busy = useRef(false);
  const connection = usePublishedConnection();
  const modal = usePageModal();
  const id = useId();

  // The preference, as main keeps it. Without the settings bridge the rail
  // starts collapsed and the choice lasts for this window.
  useEffect(() => {
    const s = settingsBridge();
    if (s?.settings === undefined) return;
    let live = true;
    void s.settings().then(
      (kept) => {
        if (live) setExpanded(kept.serverRailExpanded);
      },
      () => undefined,
    );
    return () => {
      live = false;
    };
  }, []);

  function toggle(): void {
    const next = !keptExpanded;
    setExpanded(next);
    setPeek(null);
    const set = settingsBridge()?.settingsSet;
    if (set === undefined) return;
    void set({ serverRailExpanded: next }).then(
      (result) => {
        if (!result.ok) setExpanded(!next);
      },
      () => {
        setExpanded(!next);
      },
    );
  }

  function switchTo(target: ProfileView): void {
    if (busy.current || target.active) return;
    const b = bridge();
    if (b === undefined) return;
    busy.current = true;
    setSwitching(target.id);
    // Main replaces this page when the switch lands: the promise may never
    // settle here. A refusal switched nothing.
    void b.profileSwitch(target.id)
      .then(
        (answer) => {
          if (answer !== true && answer !== false) onRefused(target.id, answer);
        },
        () => undefined,
      )
      .finally(() => {
        busy.current = false;
        setSwitching(null);
      });
  }

  // The window-wide keys, read through a ref: the listener is added once.
  const latest = useRef({ profiles, switchTo, modal });
  latest.current = { profiles, switchTo, modal };
  useEffect(() => {
    function onKey(event: globalThis.KeyboardEvent): void {
      const primary = isMac() ? event.metaKey && !event.ctrlKey : event.ctrlKey && !event.metaKey;
      const digit = primary && !event.altKey && !event.shiftKey
        ? /^Digit([1-9])$/.exec(event.code)?.[1] ?? (/^[1-9]$/.test(event.key) ? event.key : undefined)
        : undefined;
      const step = primary && !event.altKey && event.shiftKey
        ? event.key === 'ArrowDown' ? 1 : event.key === 'ArrowUp' ? -1 : null
        : null;
      if (digit === undefined && step === null) return;
      const now = latest.current;
      // A held key's repeats switch nothing: one press, one switch.
      if (event.repeat || event.defaultPrevented || event.isComposing || isTyping(event.target) || now.modal || dialogOpen()) return;
      if (digit !== undefined) {
        const target = now.profiles[Number(digit) - 1];
        if (target === undefined) return;
        event.preventDefault();
        now.switchTo(target);
        return;
      }
      if (step === null) return;
      event.preventDefault();
      const at = now.profiles.findIndex((p) => p.active);
      const target = now.profiles[at === -1 ? (step === 1 ? 0 : now.profiles.length - 1) : at + step];
      if (target !== undefined) now.switchTo(target);
    }
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('keydown', onKey);
    };
  }, []);

  const roving = Math.min(focusAt, Math.max(0, profiles.length - 1));

  function onEntryKey(event: KeyboardEvent<HTMLButtonElement>, index: number): void {
    if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
    if (event.key === 'Enter') {
      // The switch itself, not the button's own click after it. A held
      // Enter's repeats switch nothing (nor click): one press, one switch.
      event.preventDefault();
      if (event.repeat) return;
      const target = profiles[index];
      if (target !== undefined) switchTo(target);
      return;
    }
    const last = profiles.length - 1;
    const to = event.key === 'ArrowDown' ? Math.min(last, index + 1)
      : event.key === 'ArrowUp' ? Math.max(0, index - 1)
      : event.key === 'Home' ? 0
      : event.key === 'End' ? last
      : null;
    if (to === null) return;
    event.preventDefault();
    setFocusAt(to);
    entries.current[to]?.focus();
  }

  // Collapsed, the card beside the hovered or focused entry (or the one being
  // switched to) says its name, account and state. It is placed by a custom
  // property, as CSP allows no inline style.
  const shown = expanded ? undefined : profiles.find((p) => p.id === (peek ?? switching));
  const shownAt = shown === undefined ? -1 : profiles.indexOf(shown);
  useLayoutEffect(() => {
    const entry = shownAt === -1 ? null : entries.current[shownAt];
    if (entry === null || entry === undefined || card.current === null) return;
    const box = entry.getBoundingClientRect();
    card.current.style.setProperty('--desktop-rail-card-top', `${String(Math.round(box.top))}px`);
  }, [shownAt, profiles.length]);

  const leave = (profileId: string) => () => {
    setPeek((now) => (now === profileId ? null : now));
  };

  return (
    <nav className={expanded ? 'desktop-rail expanded' : 'desktop-rail'} aria-label={rail.label} inert={modal}>
      <ul className="desktop-rail-list">
        {profiles.map((profile, index) => {
          const name = railName(profile);
          const state = railState(profile, connection, switching === profile.id);
          const stateId = `${id}-state-${String(index)}`;
          return (
            <li key={profile.id}>
              <button
                ref={(el) => {
                  entries.current[index] = el;
                }}
                type="button"
                className={`desktop-rail-entry sign-in-${profile.signIn}`}
                aria-label={name}
                aria-describedby={stateId}
                aria-busy={switching === profile.id ? true : undefined}
                {...(profile.active ? { 'aria-current': 'page' as const } : {})}
                {...(index < 9 ? { 'aria-keyshortcuts': isMac() ? `Meta+${String(index + 1)}` : `Control+${String(index + 1)}` } : {})}
                {...(expanded ? { title: `${name}\n${state}` } : {})}
                tabIndex={index === roving ? 0 : -1}
                onClick={() => {
                  setFocusAt(index);
                  switchTo(profile);
                }}
                onKeyDown={(event) => {
                  onEntryKey(event, index);
                }}
                onFocus={() => {
                  setFocusAt(index);
                  setPeek(profile.id);
                }}
                onBlur={leave(profile.id)}
                onMouseEnter={() => {
                  setPeek(profile.id);
                }}
                onMouseLeave={leave(profile.id)}
              >
                {/* The badges sit at the square's corners: the dot at the
                    top right, the count at the bottom right. The entry's
                    description says them in words. */}
                <span className="desktop-rail-mark">
                  <span aria-hidden="true">{railInitial(profile.label)}</span>
                  {!profile.active && profile.badges?.unread === true ? (
                    <span className="desktop-rail-unread" role="img" aria-label={rail.newMessages} title={rail.newMessages} />
                  ) : null}
                  {!profile.active && profile.badges !== undefined && profile.badges.decisions > 0 ? (
                    <span className="desktop-rail-decisions" role="img" aria-label={decisionsWaiting(profile.badges.decisions)} title={decisionsWaiting(profile.badges.decisions)}>
                      <span aria-hidden="true">{decisionsBadge(profile.badges.decisions)}</span>
                    </span>
                  ) : null}
                </span>
                {expanded ? (
                  <span className="desktop-rail-text" aria-hidden="true">
                    <span className="desktop-rail-label">{profile.label}</span>
                    <span className="desktop-rail-account">{profile.account ?? 'not signed in'}</span>
                  </span>
                ) : null}
                <span id={stateId} className={expanded ? 'desktop-rail-state' : 'vh'}>
                  {state}
                </span>
              </button>
            </li>
          );
        })}
      </ul>
      {shown === undefined ? null : (
        <div ref={card} className="desktop-rail-card" aria-hidden="true">
          <span className="desktop-rail-label">{shown.label}</span>
          <span className="desktop-rail-account">{shown.account ?? 'not signed in'}</span>
          <span className="desktop-rail-state">{railState(shown, connection, switching === shown.id)}</span>
        </div>
      )}
      <div className="desktop-rail-actions">
        {onInbox === undefined ? null : (
          <button type="button" className="desktop-rail-action" aria-label={rail.inbox} title={rail.inbox} aria-expanded={inboxOpen} onClick={onInbox}>
            <span className="desktop-rail-glyph" aria-hidden="true">
              ✉
            </span>
            {expanded ? <span aria-hidden="true">{rail.inbox}</span> : null}
          </button>
        )}
        <button type="button" className="desktop-rail-action" aria-label={rail.add} title={rail.add} onClick={onAdd}>
          <span className="desktop-rail-glyph" aria-hidden="true">
            +
          </span>
          {expanded ? <span aria-hidden="true">{rail.add}</span> : null}
        </button>
        <button type="button" className="desktop-rail-action" aria-label={rail.manage} title={rail.manage} aria-expanded={manageOpen} onClick={onManage}>
          <span className="desktop-rail-glyph" aria-hidden="true">
            ≡
          </span>
          {expanded ? <span aria-hidden="true">{rail.manage}</span> : null}
        </button>
        {roomy ? (
          <button
            type="button"
            className="desktop-rail-action desktop-rail-toggle"
            aria-label={expanded ? rail.collapse : rail.expand}
            title={expanded ? rail.collapse : rail.expand}
            onClick={toggle}
          >
            <span className="desktop-rail-glyph" aria-hidden="true">
              {expanded ? '‹' : '›'}
            </span>
            {expanded ? <span aria-hidden="true">{rail.collapse}</span> : null}
          </button>
        ) : null}
      </div>
    </nav>
  );
}
