// The inbox across every saved server (issue #3037): the state mapping, the
// rows in words, the switch on activation, the live state of the server in
// force, and the keyboard.
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { publishConnection } from '../../../state/connection';
import { publishDecisions, publishUnread } from '../../../state/unread';
import type { CompatView, ProfileBadges, ProfileSignIn, ProfileSwitchRefusal, ProfilesView, ProfileView } from '../bridge';
import { Inbox, inboxState, inboxWords, type InboxState, type LiveState } from './Inbox';

const ID_A = 'a'.repeat(32);
const ID_B = 'b'.repeat(32);
const ID_C = 'c'.repeat(32);
const ID_D = 'd'.repeat(32);

function profile(id: string, label: string, active: boolean, signIn: ProfileSignIn, badges?: ProfileBadges): ProfileView {
  return { id, label, host: `${label}.example`, origin: `https://${label}.example`, account: signIn === 'signed-out' ? null : 'ada', active, signIn, ...(badges === undefined ? {} : { badges }) };
}

const compat: CompatView = { state: 'supported', server: 'v1.0.0', desktop: '0.0.0', override: false, invalid: null };

function view(profiles: readonly ProfileView[]): ProfilesView {
  return { profiles, active: profiles.find((p) => p.active)?.id ?? null, storage: { kind: 'protected' }, keep: true, keepHelp: null, recovery: false, notice: null, compat, platform: 'linux' };
}

const NONE: LiveState = { connection: null, unread: null, decisions: null };

describe('inboxState', () => {
  const rows: readonly [string, ProfileView, LiveState, InboxState, string][] = [
    ['another server with new messages', profile(ID_B, 'work', false, 'kept', { unread: true, decisions: 0 }), NONE, { kind: 'news', unread: true, decisions: 0 }, 'New messages'],
    ['another server with decisions', profile(ID_B, 'work', false, 'kept', { unread: false, decisions: 3 }), NONE, { kind: 'news', unread: false, decisions: 3 }, '3 decisions waiting'],
    ['another server with both', profile(ID_B, 'work', false, 'this-run', { unread: true, decisions: 1 }), NONE, { kind: 'news', unread: true, decisions: 1 }, 'New messages · 1 decision waiting'],
    ['another server, nothing new', profile(ID_B, 'work', false, 'kept', { unread: false, decisions: 0 }), NONE, { kind: 'quiet' }, 'Nothing new'],
    ['another server whose sign-in ended', profile(ID_B, 'work', false, 'ended'), NONE, { kind: 'signed-out' }, 'Signed out'],
    ['another server never signed in', profile(ID_B, 'work', false, 'signed-out'), NONE, { kind: 'signed-out' }, 'Signed out'],
    ['another server unreachable', profile(ID_B, 'work', false, 'unreachable'), NONE, { kind: 'unreachable' }, 'Can’t reach server'],
    ['another server not polled', profile(ID_B, 'work', false, 'kept'), NONE, { kind: 'unknown' }, 'Not checked'],
    // The one in force: its live client, never main's poll.
    ['in force, live unread', profile(ID_A, 'home', true, 'kept', { unread: false, decisions: 9 }), { connection: 'connected', unread: true, decisions: 0 }, { kind: 'news', unread: true, decisions: 0 }, 'New messages'],
    ['in force, live decisions', profile(ID_A, 'home', true, 'kept'), { connection: 'connected', unread: false, decisions: 2 }, { kind: 'news', unread: false, decisions: 2 }, '2 decisions waiting'],
    ['in force, nothing', profile(ID_A, 'home', true, 'kept'), { connection: 'connected', unread: false, decisions: 0 }, { kind: 'quiet' }, 'Nothing new'],
    ['in force, signed out', profile(ID_A, 'home', true, 'kept'), { connection: 'signedOut', unread: null, decisions: null }, { kind: 'signed-out' }, 'Signed out'],
    ['in force, reconnecting', profile(ID_A, 'home', true, 'kept'), { connection: 'reconnecting', unread: false, decisions: 0 }, { kind: 'unreachable' }, 'Can’t reach server'],
    ['in force, paused', profile(ID_A, 'home', true, 'paused'), NONE, { kind: 'paused' }, 'Sign-in paused for this server version'],
    ['in force, nothing read yet', profile(ID_A, 'home', true, 'kept'), { connection: 'connecting', unread: null, decisions: null }, { kind: 'unknown' }, 'Not checked'],
  ];
  it.each(rows)('%s', (_name, p, live, want, words) => {
    expect(inboxState(p, live)).toEqual(want);
    expect(inboxWords(want)).toBe(words);
  });
});

function install(switchTo: (id: string | null) => Promise<boolean | ProfileSwitchRefusal> = () => new Promise<boolean>(() => undefined)) {
  const profileSwitch = vi.fn(switchTo);
  Object.defineProperty(window, 'conchDesktop', { value: { profileSwitch }, configurable: true, writable: true });
  return profileSwitch;
}

const four = view([
  profile(ID_A, 'home', true, 'kept'),
  profile(ID_B, 'work', false, 'kept', { unread: true, decisions: 2 }),
  profile(ID_C, 'club', false, 'ended'),
  profile(ID_D, 'lab', false, 'unreachable'),
]);

function draw(v: ProfilesView = four, handlers: { onClose?: () => void; onRefused?: (id: string) => void } = {}) {
  return render(<Inbox view={v} onClose={handlers.onClose ?? (() => undefined)} onRefused={handlers.onRefused ?? (() => undefined)} />);
}

const inbox = () => screen.getByRole('region', { name: 'Inbox' });
const rows = () => within(inbox()).getAllByRole('listitem').map((item) => within(item).getByRole('button'));

afterEach(() => {
  cleanup();
  Reflect.deleteProperty(window, 'conchDesktop');
  publishConnection(null);
  publishUnread('channels', null);
  publishUnread('dms', null);
  publishDecisions(null);
});

describe('Inbox', () => {
  it('lists every saved server in order, each with its state in words', () => {
    install();
    publishConnection('connected');
    publishUnread('channels', false);
    draw();
    expect(rows().map((b) => b.getAttribute('aria-label'))).toEqual([
      'home — ada, this server: Nothing new',
      'work — ada: New messages · 2 decisions waiting',
      'club — ada: Signed out',
      'lab — ada: Can’t reach server',
    ]);
    // The words are drawn, not only named: never a colour alone (UX-22).
    expect(rows()[1]?.textContent).toContain('New messages · 2 decisions waiting');
    expect(rows()[0]?.getAttribute('aria-current')).toBe('page');
  });

  it('the row in force follows the live client', () => {
    install();
    publishConnection('connected');
    publishUnread('channels', false);
    publishUnread('dms', true);
    publishDecisions(0);
    draw();
    expect(rows()[0]?.getAttribute('aria-label')).toBe('home — ada, this server: New messages');
    act(() => {
      publishUnread('dms', false);
    });
    expect(rows()[0]?.getAttribute('aria-label')).toBe('home — ada, this server: Nothing new');
    act(() => {
      publishDecisions(2);
    });
    expect(rows()[0]?.getAttribute('aria-label')).toBe('home — ada, this server: 2 decisions waiting');
    act(() => {
      publishConnection('signedOut');
    });
    expect(rows()[0]?.getAttribute('aria-label')).toBe('home — ada, this server: Signed out');
  });

  it('activating a row switches to that profile id, and the row in force only closes', () => {
    const profileSwitch = install();
    const onClose = vi.fn();
    draw(four, { onClose });
    fireEvent.click(rows()[2] as HTMLElement);
    expect(profileSwitch).toHaveBeenCalledWith(ID_C);
    fireEvent.click(rows()[1] as HTMLElement);
    expect(profileSwitch).toHaveBeenLastCalledWith(ID_B);
    fireEvent.click(rows()[0] as HTMLElement);
    expect(profileSwitch).toHaveBeenCalledTimes(2);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('a switch refused for an operator’s window-only sign-in asks first', async () => {
    install(() => Promise.resolve('operator-window-only'));
    const onRefused = vi.fn();
    draw(four, { onRefused });
    fireEvent.click(rows()[1] as HTMLElement);
    await act(async () => {
      await Promise.resolve();
    });
    expect(onRefused).toHaveBeenCalledWith(ID_B, 'operator-window-only');
  });

  it('is reachable by keyboard: rows are buttons in the tab order, Escape closes', () => {
    install();
    const onClose = vi.fn();
    draw(four, { onClose });
    for (const row of rows()) {
      expect(row.tagName).toBe('BUTTON');
      expect(row.tabIndex).toBe(0);
    }
    rows()[1]?.focus();
    fireEvent.keyDown(rows()[1] as HTMLElement, { key: 'Escape' });
    expect(onClose).toHaveBeenCalledTimes(1);
    fireEvent.click(within(inbox()).getByRole('button', { name: 'Close inbox' }));
    expect(onClose).toHaveBeenCalledTimes(2);
  });

  it('draws only what the profiles view carries: no origin, no host beyond the label', () => {
    install();
    draw();
    expect(inbox().textContent).not.toContain('https://');
  });
});
