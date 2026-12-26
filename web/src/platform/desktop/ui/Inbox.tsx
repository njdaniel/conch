// The inbox across every saved server (issue #3037): one row per server, in
// the order main keeps them, each saying in words what waits there: new
// messages, decisions waiting, signed out, can't reach, nothing new, or not
// checked. Activating a row switches to that server with the existing
// profileSwitch call (main's own checks; a refused switch away from an
// operator's window-only sign-in asks first, as the rail does).
//
// Input: the profiles view main already sends (id, label, account, sign-in
// word, and for a server not in force its badges of exactly { unread,
// decisions }), plus, for the server in force, the live client's own state:
// its connection, whether anything is unread (state/unread) and the approvals
// waiting for the person's decision (state/unread, published by
// useOpenApprovals; the shell never loads the client's request layer). No new data crosses
// from main. Output: the list and the switch. It owns nothing it keeps.
//
// Keyboard: each row is a button in the tab order; Escape closes the inbox.
// The state is always written, never a colour alone (UX-22).
import { useId, type KeyboardEvent } from 'react';

import { usePublishedConnection, type ConnectionState } from '../../../state/connection';
import { usePublishedWaiting } from '../../../state/unread';
import { bridge } from '../access';
import type { ProfileSwitchRefusal, ProfileView, ProfilesView } from '../bridge';
import { decisionsWaiting, inboxText, rail, railName, signInWords } from './text';
import './inbox.css';

// What one server's row says.
export type InboxState =
  | { readonly kind: 'news'; readonly unread: boolean; readonly decisions: number }
  | { readonly kind: 'quiet' }
  | { readonly kind: 'signed-out' }
  | { readonly kind: 'unreachable' }
  | { readonly kind: 'paused' }
  | { readonly kind: 'unknown' };

// The live client's state, for the server in force only. null: not known
// (no session mounted, or nothing read yet).
export interface LiveState {
  readonly connection: ConnectionState | null;
  readonly unread: boolean | null;
  readonly decisions: number | null;
}

function counted(unread: boolean, decisions: number): InboxState {
  return unread || decisions > 0 ? { kind: 'news', unread, decisions } : { kind: 'quiet' };
}

// inboxState maps a server to its row's state: the one in force from its
// live client, the others from main's poll and sign-in word.
export function inboxState(profile: ProfileView, live: LiveState): InboxState {
  if (profile.active) {
    if (profile.signIn === 'paused') return { kind: 'paused' };
    if (live.connection === 'signedOut') return { kind: 'signed-out' };
    if (live.connection === 'reconnecting' || profile.signIn === 'unreachable') return { kind: 'unreachable' };
    if (live.connection === null && (profile.signIn === 'signed-out' || profile.signIn === 'ended')) return { kind: 'signed-out' };
    if (live.unread === null && live.decisions === null) return { kind: 'unknown' };
    return counted(live.unread === true, Math.max(0, live.decisions ?? 0));
  }
  switch (profile.signIn) {
    case 'ended':
    case 'signed-out':
      return { kind: 'signed-out' };
    case 'unreachable':
      return { kind: 'unreachable' };
    default:
      break;
  }
  if (profile.badges === undefined) return { kind: 'unknown' };
  return counted(profile.badges.unread, Math.max(0, Math.trunc(profile.badges.decisions)));
}

// The row's state in words.
export function inboxWords(state: InboxState): string {
  switch (state.kind) {
    case 'news': {
      const words: string[] = [];
      if (state.unread) words.push(rail.newMessages);
      if (state.decisions > 0) words.push(decisionsWaiting(state.decisions));
      return words.join(' · ');
    }
    case 'quiet':
      return inboxText.nothingNew;
    case 'signed-out':
      return inboxText.signedOut;
    case 'unreachable':
      return inboxText.unreachable;
    case 'paused':
      return signInWords.paused;
    case 'unknown':
      return inboxText.notChecked;
  }
}

// A row's accessible name: the server, its account, and its state in words.
export function inboxName(profile: ProfileView, words: string): string {
  return `${railName(profile)}${profile.active ? `, ${inboxText.here.toLowerCase()}` : ''}: ${words}`;
}

// useLiveState reads the live client's state for the server in force.
export function useLiveState(): LiveState {
  const connection = usePublishedConnection();
  const { unread, decisions } = usePublishedWaiting();
  return { connection, unread, decisions };
}

interface Props {
  readonly view: ProfilesView;
  readonly onClose: () => void;
  // Main refused the switch: the sign-in in force is an operator's for this
  // window only (issue #2724). The person is asked before it is tried again.
  readonly onRefused: (target: string, refusal: ProfileSwitchRefusal) => void;
}

export function Inbox({ view, onClose, onRefused }: Props) {
  const live = useLiveState();
  const id = useId();

  function activate(profile: ProfileView): void {
    if (profile.active) {
      onClose();
      return;
    }
    const b = bridge();
    if (b === undefined) return;
    // Main replaces this page when the switch lands. A refusal switched nothing.
    void b.profileSwitch(profile.id).then(
      (answer) => {
        if (answer !== true && answer !== false) onRefused(profile.id, answer);
      },
      () => undefined,
    );
  }

  function onKey(event: KeyboardEvent<HTMLElement>): void {
    if (event.key !== 'Escape' || event.defaultPrevented) return;
    event.preventDefault();
    onClose();
  }

  return (
    <section className="desktop-inbox" aria-labelledby={`${id}-heading`} onKeyDown={onKey}>
      <h2 id={`${id}-heading`}>{inboxText.heading}</h2>
      <p className="desktop-settings-note">{inboxText.hint}</p>
      <ul className="desktop-inbox-list">
        {view.profiles.map((profile) => {
          const state = inboxState(profile, profile.active ? live : { connection: null, unread: null, decisions: null });
          const words = inboxWords(state);
          return (
            <li key={profile.id}>
              <button
                type="button"
                className={`desktop-inbox-row inbox-${state.kind}`}
                aria-label={inboxName(profile, words)}
                {...(profile.active ? { 'aria-current': 'page' as const } : {})}
                onClick={() => {
                  activate(profile);
                }}
              >
                <span className="desktop-inbox-name">{profile.label}</span>
                <span className="desktop-inbox-account">
                  {profile.account ?? 'not signed in'}
                  {profile.active ? ` · ${inboxText.here}` : ''}
                </span>
                <span className="desktop-inbox-state">{words}</span>
              </button>
            </li>
          );
        })}
      </ul>
      <button type="button" onClick={onClose}>
        {inboxText.close}
      </button>
    </section>
  );
}
