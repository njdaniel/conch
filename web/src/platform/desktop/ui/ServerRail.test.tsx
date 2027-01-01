// The server rail (issue #2725): order, names, the active mark, the expanded
// and collapsed views, each sign-in state in words, the keys and Switching….
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { setPageModal } from '../../../pageModal';
import { publishConnection } from '../../../state/connection';
import type { CompatView, DesktopSettingsView, ProfileSignIn, ProfileSwitchRefusal, ProfilesView, ProfileView, SettingsResult } from '../bridge';
import { ServerRail } from './ServerRail';
import { rail, signInWords } from './text';

const ID_A = 'a'.repeat(32);
const ID_B = 'b'.repeat(32);
const ID_C = 'c'.repeat(32);

function profile(id: string, label: string, account: string | null, active: boolean, signIn: ProfileSignIn = account === null ? 'signed-out' : 'kept'): ProfileView {
  return { id, label, host: `${label}.example`, origin: `https://${label}.example`, account, active, signIn };
}

const compat: CompatView = { state: 'supported', server: 'v1.0.0', desktop: '0.0.0', override: false, invalid: null };

function view(profiles: readonly ProfileView[]): ProfilesView {
  return {
    profiles,
    active: profiles.find((p) => p.active)?.id ?? null,
    storage: { kind: 'protected' },
    keep: true,
    keepHelp: null,
    recovery: false,
    notice: null,
    compat,
    platform: 'linux',
  };
}

const three = view([profile(ID_A, 'home', 'ada', true), profile(ID_B, 'work', 'grace', false), profile(ID_C, 'club', null, false)]);

const settingsView = (serverRailExpanded: boolean): DesktopSettingsView => ({
  closeToTray: false, launchAtLogin: false, trayWorking: false, trayDetected: false, trayConfirmed: false, launchAvailable: true, serverRailExpanded, checkForUpdates: true, checkOtherServers: true, notifyOtherServers: true,
});

interface Fake {
  readonly profileSwitch: ReturnType<typeof vi.fn<(id: string | null) => Promise<boolean | ProfileSwitchRefusal>>>;
  readonly settingsSet: ReturnType<typeof vi.fn<(change: { readonly serverRailExpanded?: boolean }) => Promise<SettingsResult>>>;
}

function install(options: { switchTo?: (id: string | null) => Promise<boolean | ProfileSwitchRefusal>; expanded?: boolean } = {}): Fake {
  const profileSwitch = vi.fn(options.switchTo ?? (() => new Promise<boolean>(() => undefined)));
  const settingsSet = vi.fn((change: { readonly serverRailExpanded?: boolean }) => Promise.resolve<SettingsResult>({ ok: true, view: settingsView(change.serverRailExpanded === true) }));
  const settings = () => Promise.resolve(settingsView(options.expanded ?? false));
  Object.defineProperty(window, 'conchDesktop', { value: { profileSwitch, settings, settingsSet }, configurable: true, writable: true });
  return { profileSwitch, settingsSet };
}

function draw(v: ProfilesView = three, handlers: { onAdd?: () => void; onManage?: () => void; onRefused?: (id: string, refusal: ProfileSwitchRefusal) => void } = {}) {
  return render(
    <ServerRail view={v} manageOpen={false} onAdd={handlers.onAdd ?? (() => undefined)} onManage={handlers.onManage ?? (() => undefined)} onRefused={handlers.onRefused ?? (() => undefined)} />,
  );
}

const nav = () => screen.getByRole('navigation', { name: 'Servers' });
const entries = () => within(nav()).getAllByRole('listitem').map((item) => within(item).getByRole('button'));
const entry = (name: string) => within(nav()).getByRole('button', { name });
function described(button: HTMLElement): string {
  const id = button.getAttribute('aria-describedby');
  return id === null ? '' : (document.getElementById(id)?.textContent ?? '');
}

// Lets the settings read at mount land.
async function settle(): Promise<void> {
  await act(async () => {
    await Promise.resolve();
  });
}

afterEach(() => {
  cleanup();
  Reflect.deleteProperty(window, 'conchDesktop');
  publishConnection(null);
  setPageModal(false);
  Object.defineProperty(navigator, 'platform', { value: 'Linux x86_64', configurable: true });
});

describe('entries', () => {
  it('lists every profile in store order, named "<label> — <account>", with the active one marked', async () => {
    install();
    draw();
    await settle();
    expect(entries().map((b) => b.getAttribute('aria-label'))).toEqual(['home — ada', 'work — grace', 'club — not signed in']);
    expect(entries().map((b) => b.textContent.charAt(0))).toEqual(['H', 'W', 'C']);
    expect(entry('home — ada').getAttribute('aria-current')).toBe('page');
    expect(entry('work — grace').hasAttribute('aria-current')).toBe(false);
    expect(entry('club — not signed in').hasAttribute('aria-current')).toBe(false);
    // Add a server and Manage servers end the rail.
    expect(within(nav()).getByRole('button', { name: 'Add a server' })).toBeTruthy();
    expect(within(nav()).getByRole('button', { name: 'Manage servers' })).toBeTruthy();
  });

  it('Add a server and Manage servers ask the panel', async () => {
    install();
    const onAdd = vi.fn();
    const onManage = vi.fn();
    draw(three, { onAdd, onManage });
    await settle();
    fireEvent.click(within(nav()).getByRole('button', { name: 'Add a server' }));
    fireEvent.click(within(nav()).getByRole('button', { name: 'Manage servers' }));
    expect(onAdd).toHaveBeenCalledTimes(1);
    expect(onManage).toHaveBeenCalledTimes(1);
  });

  it.each(Object.entries(signInWords) as [ProfileSignIn, string][])('says %s in words, not by colour alone', async (signIn, words) => {
    install();
    draw(view([profile(ID_A, 'home', 'ada', true), profile(ID_B, 'work', 'grace', false, signIn)]));
    await settle();
    // An inactive server is unreachable only by its badge poll (issue
    // #2727), and says so in the rail's own words.
    expect(described(entry('work — grace'))).toBe(signIn === 'unreachable' ? rail.unreachable : words);
  });

  it('the active entry leads with the lobby’s connection: Connected, Reconnecting, Signed out', async () => {
    install();
    draw();
    await settle();
    const home = entry('home — ada');
    expect(described(home)).toBe(signInWords.kept);
    act(() => {
      publishConnection('connected');
    });
    expect(described(home)).toBe(`Connected · ${signInWords.kept}`);
    act(() => {
      publishConnection('reconnecting');
    });
    expect(described(home)).toBe(`Reconnecting · ${signInWords.kept}`);
    act(() => {
      publishConnection('signedOut');
    });
    expect(described(home)).toBe('Signed out');
    // An inactive entry never shows the active one's connection.
    expect(described(entry('work — grace'))).toBe(signInWords.kept);
  });
});

describe('collapsed and expanded', () => {
  it('collapsed shows squares; hover or focus shows the name and account beside the entry', async () => {
    install();
    const { container } = draw();
    await settle();
    expect(container.querySelector('.desktop-rail-text')).toBeNull();
    expect(container.querySelector('.desktop-rail-card')).toBeNull();
    fireEvent.mouseEnter(entry('work — grace'));
    const card = container.querySelector('.desktop-rail-card');
    expect(card?.textContent).toContain('work');
    expect(card?.textContent).toContain('grace');
    expect(card?.textContent).toContain(signInWords.kept);
    fireEvent.mouseLeave(entry('work — grace'));
    expect(container.querySelector('.desktop-rail-card')).toBeNull();
    act(() => {
      entry('club — not signed in').focus();
    });
    expect(container.querySelector('.desktop-rail-card')?.textContent).toContain('not signed in');
  });

  it('expands to show label and account as text, and keeps the choice in main’s settings', async () => {
    const fake = install();
    const { container } = draw();
    await settle();
    fireEvent.click(within(nav()).getByRole('button', { name: 'Show server names' }));
    expect(nav().classList.contains('expanded')).toBe(true);
    expect(fake.settingsSet).toHaveBeenCalledWith({ serverRailExpanded: true });
    const text = container.querySelector('.desktop-rail-text');
    expect(text?.textContent).toBe('homeada');
    // The names do not change: the text is the same for every reader.
    expect(entries().map((b) => b.getAttribute('aria-label'))).toEqual(['home — ada', 'work — grace', 'club — not signed in']);
    expect(entry('work — grace').getAttribute('title')).toBe(`work — grace\n${signInWords.kept}`);
    fireEvent.mouseEnter(entry('work — grace'));
    expect(container.querySelector('.desktop-rail-card')).toBeNull();
    fireEvent.click(within(nav()).getByRole('button', { name: 'Hide server names' }));
    expect(nav().classList.contains('expanded')).toBe(false);
    expect(fake.settingsSet).toHaveBeenLastCalledWith({ serverRailExpanded: false });
  });

  it('starts expanded when main says so', async () => {
    install({ expanded: true });
    draw();
    await settle();
    expect(nav().classList.contains('expanded')).toBe(true);
  });

  it('below 1200px it is drawn collapsed with no toggle, and the kept choice returns when the window widens', async () => {
    let matches = false;
    const listeners = new Set<() => void>();
    const query = {
      get matches() {
        return matches;
      },
      addEventListener: (_: string, listener: () => void) => { listeners.add(listener); },
      removeEventListener: (_: string, listener: () => void) => { listeners.delete(listener); },
    };
    const matchMedia = vi.fn((media: string) => {
      expect(media).toBe('(min-width: 1200px)');
      return query;
    });
    Object.defineProperty(window, 'matchMedia', { value: matchMedia, configurable: true, writable: true });
    try {
      const fake = install({ expanded: true });
      draw();
      await settle();
      expect(nav().classList.contains('expanded')).toBe(false);
      expect(within(nav()).queryByRole('button', { name: 'Hide server names' })).toBeNull();
      expect(within(nav()).queryByRole('button', { name: 'Show server names' })).toBeNull();
      // The hover card still names the entry.
      fireEvent.mouseEnter(entry('work — grace'));
      expect(nav().querySelector('.desktop-rail-card')?.textContent).toContain('grace');
      fireEvent.mouseLeave(entry('work — grace'));

      act(() => {
        matches = true;
        for (const listener of listeners) listener();
      });
      expect(nav().classList.contains('expanded')).toBe(true);
      expect(within(nav()).queryByRole('button', { name: 'Hide server names' })).not.toBeNull();
      expect(fake.settingsSet).not.toHaveBeenCalled();
    } finally {
      Reflect.deleteProperty(window, 'matchMedia');
    }
  });
});

describe('switching', () => {
  it('a click switches through profileSwitch; the target says Switching… and further clicks wait', async () => {
    let finish: (value: boolean) => void = () => undefined;
    const fake = install({ switchTo: () => new Promise<boolean>((resolve) => { finish = resolve; }) });
    draw();
    await settle();
    fireEvent.click(entry('work — grace'));
    expect(fake.profileSwitch).toHaveBeenCalledWith(ID_B);
    expect(described(entry('work — grace'))).toBe('Switching…');
    expect(entry('work — grace').getAttribute('aria-busy')).toBe('true');
    fireEvent.click(entry('club — not signed in'));
    fireEvent.keyDown(document.body, { key: '3', code: 'Digit3', ctrlKey: true });
    expect(fake.profileSwitch).toHaveBeenCalledTimes(1);
    await act(async () => {
      finish(false);
      await Promise.resolve();
    });
    expect(described(entry('work — grace'))).toBe(signInWords.kept);
    fireEvent.click(entry('club — not signed in'));
    expect(fake.profileSwitch).toHaveBeenLastCalledWith(ID_C);
  });

  it('the active entry switches nothing', async () => {
    const fake = install();
    draw();
    await settle();
    fireEvent.click(entry('home — ada'));
    expect(fake.profileSwitch).not.toHaveBeenCalled();
  });

  it('a refusal for an operator’s window-only sign-in goes to the confirmation', async () => {
    install({ switchTo: () => Promise.resolve('operator-window-only') });
    const onRefused = vi.fn();
    draw(three, { onRefused });
    await settle();
    await act(async () => {
      fireEvent.click(entry('work — grace'));
      await Promise.resolve();
    });
    expect(onRefused).toHaveBeenCalledWith(ID_B, 'operator-window-only');
  });

  it('a refusal for a live call goes to the confirmation, with where the call is (issue #2726)', async () => {
    const refusal: ProfileSwitchRefusal = { refusal: 'in-call', where: '#lounge on home' };
    install({ switchTo: () => Promise.resolve(refusal) });
    const onRefused = vi.fn();
    draw(three, { onRefused });
    await settle();
    await act(async () => {
      fireEvent.click(entry('work — grace'));
      await Promise.resolve();
    });
    expect(onRefused).toHaveBeenCalledWith(ID_B, refusal);
  });
});

describe('keys', () => {
  it('searches for a dialog only for a shortcut, which still stops behind one', async () => {
    const fake = install({ switchTo: () => Promise.resolve(false) });
    draw();
    await settle();
    const composer = document.createElement('textarea');
    composer.id = 'composer-text';
    document.body.append(composer);
    const searches = vi.spyOn(document, 'querySelectorAll');
    const shortcuts: KeyboardEventInit[] = [
      { key: '2', code: 'Digit2', ctrlKey: true },
      { key: 'ArrowDown', ctrlKey: true, shiftKey: true },
      { key: 'ArrowUp', ctrlKey: true, shiftKey: true },
    ];
    try {
      for (const target of [composer, document.body]) {
        searches.mockClear();
        fireEvent.keyDown(target, { key: 'a' });
        expect(searches).not.toHaveBeenCalled();
      }
      for (const shortcut of shortcuts) {
        searches.mockClear();
        fireEvent.keyDown(document.body, shortcut);
        expect(searches).toHaveBeenCalled();
        await settle();
      }

      const dialog = document.createElement('div');
      dialog.setAttribute('role', 'dialog');
      document.body.append(dialog);
      try {
        fake.profileSwitch.mockClear();
        for (const shortcut of shortcuts) {
          searches.mockClear();
          fireEvent.keyDown(document.body, shortcut);
          expect(searches).toHaveBeenCalled();
          expect(fake.profileSwitch).not.toHaveBeenCalled();
        }
      } finally {
        dialog.remove();
      }
    } finally {
      searches.mockRestore();
      composer.remove();
    }
  });

  it('Ctrl+1 … Ctrl+9 switch to entries 1–9', async () => {
    const fake = install({ switchTo: () => Promise.resolve(false) });
    draw();
    await settle();
    fireEvent.keyDown(document.body, { key: '2', code: 'Digit2', ctrlKey: true });
    expect(fake.profileSwitch).toHaveBeenLastCalledWith(ID_B);
    await settle();
    fireEvent.keyDown(document.body, { key: '3', code: 'Digit3', ctrlKey: true });
    expect(fake.profileSwitch).toHaveBeenLastCalledWith(ID_C);
    await settle();
    // No entry 9; Ctrl+1 is the active one.
    fireEvent.keyDown(document.body, { key: '9', code: 'Digit9', ctrlKey: true });
    fireEvent.keyDown(document.body, { key: '1', code: 'Digit1', ctrlKey: true });
    expect(fake.profileSwitch).toHaveBeenCalledTimes(2);
  });

  it('uses Cmd, not Ctrl, on macOS', async () => {
    Object.defineProperty(navigator, 'platform', { value: 'MacIntel', configurable: true });
    const fake = install({ switchTo: () => Promise.resolve(false) });
    draw();
    await settle();
    fireEvent.keyDown(document.body, { key: '2', code: 'Digit2', ctrlKey: true });
    expect(fake.profileSwitch).not.toHaveBeenCalled();
    fireEvent.keyDown(document.body, { key: '2', code: 'Digit2', metaKey: true });
    expect(fake.profileSwitch).toHaveBeenLastCalledWith(ID_B);
    expect(entry('work — grace').getAttribute('aria-keyshortcuts')).toBe('Meta+2');
  });

  it('Ctrl+Shift+↓/↑ move to the next or previous entry', async () => {
    const fake = install({ switchTo: () => Promise.resolve(false) });
    draw(view([profile(ID_A, 'home', 'ada', false), profile(ID_B, 'work', 'grace', true), profile(ID_C, 'club', null, false)]));
    await settle();
    fireEvent.keyDown(document.body, { key: 'ArrowDown', ctrlKey: true, shiftKey: true });
    expect(fake.profileSwitch).toHaveBeenLastCalledWith(ID_C);
    await settle();
    fireEvent.keyDown(document.body, { key: 'ArrowUp', ctrlKey: true, shiftKey: true });
    expect(fake.profileSwitch).toHaveBeenLastCalledWith(ID_A);
  });

  it('none of them fire while typing, behind a modal, or in a dialog; ChannelNav’s keys are left alone', async () => {
    const fake = install({ switchTo: () => Promise.resolve(false) });
    draw();
    await settle();
    const field = document.createElement('input');
    const editor = document.createElement('textarea');
    document.body.append(field, editor);
    try {
      for (const target of [field, editor]) {
        fireEvent.keyDown(target, { key: '2', code: 'Digit2', ctrlKey: true });
        fireEvent.keyDown(target, { key: 'ArrowDown', ctrlKey: true, shiftKey: true });
      }
      fireEvent.keyDown(document.body, { key: 'ArrowDown', altKey: true });
      fireEvent.keyDown(document.body, { key: 'ArrowDown', altKey: true, shiftKey: true });
      fireEvent.keyDown(document.body, { key: 'k', ctrlKey: true });
      fireEvent.keyDown(document.body, { key: '2', code: 'Digit2', ctrlKey: true, altKey: true });
      act(() => {
        setPageModal(true);
      });
      fireEvent.keyDown(document.body, { key: '2', code: 'Digit2', ctrlKey: true });
      act(() => {
        setPageModal(false);
      });
      const dialog = document.createElement('div');
      dialog.setAttribute('role', 'dialog');
      document.body.append(dialog);
      fireEvent.keyDown(document.body, { key: '2', code: 'Digit2', ctrlKey: true });
      dialog.remove();
      expect(fake.profileSwitch).not.toHaveBeenCalled();
    } finally {
      field.remove();
      editor.remove();
    }
  });

  it('a held key’s repeats switch nothing', async () => {
    const fake = install({ switchTo: () => Promise.resolve(false) });
    draw();
    await settle();
    fireEvent.keyDown(document.body, { key: '2', code: 'Digit2', ctrlKey: true, repeat: true });
    fireEvent.keyDown(document.body, { key: 'ArrowDown', ctrlKey: true, shiftKey: true, repeat: true });
    expect(fake.profileSwitch).not.toHaveBeenCalled();
    fireEvent.keyDown(document.body, { key: '2', code: 'Digit2', ctrlKey: true });
    expect(fake.profileSwitch).toHaveBeenCalledTimes(1);
  });

  it('none fire while an alertdialog is open (the operator’s leave confirmation)', async () => {
    const fake = install({ switchTo: () => Promise.resolve(false) });
    draw();
    await settle();
    const confirm = document.createElement('div');
    confirm.setAttribute('role', 'alertdialog');
    document.body.append(confirm);
    try {
      fireEvent.keyDown(document.body, { key: '2', code: 'Digit2', ctrlKey: true });
      fireEvent.keyDown(document.body, { key: 'ArrowDown', ctrlKey: true, shiftKey: true });
      expect(fake.profileSwitch).not.toHaveBeenCalled();
    } finally {
      confirm.remove();
    }
    fireEvent.keyDown(document.body, { key: '2', code: 'Digit2', ctrlKey: true });
    expect(fake.profileSwitch).toHaveBeenCalledTimes(1);
  });

  it('inside the rail the arrows move focus, and Enter switches', async () => {
    const fake = install({ switchTo: () => Promise.resolve(false) });
    draw();
    await settle();
    const [home, work, club] = entries();
    expect([home, work, club].map((b) => b?.tabIndex)).toEqual([0, -1, -1]);
    act(() => {
      home?.focus();
    });
    fireEvent.keyDown(home as HTMLElement, { key: 'ArrowDown' });
    expect(document.activeElement).toBe(work);
    fireEvent.keyDown(work as HTMLElement, { key: 'End' });
    expect(document.activeElement).toBe(club);
    fireEvent.keyDown(club as HTMLElement, { key: 'ArrowUp' });
    expect(document.activeElement).toBe(work);
    expect(entries().map((b) => b.tabIndex)).toEqual([-1, 0, -1]);
    expect(fake.profileSwitch).not.toHaveBeenCalled();
    fireEvent.keyDown(work as HTMLElement, { key: 'Enter' });
    expect(fake.profileSwitch).toHaveBeenCalledWith(ID_B);
  });

  it('a held Enter on an entry switches once, not on its repeats', async () => {
    const fake = install({ switchTo: () => Promise.resolve(false) });
    draw();
    await settle();
    const work = entry('work — grace');
    act(() => {
      work.focus();
    });
    expect(fireEvent.keyDown(work, { key: 'Enter', repeat: true })).toBe(false);
    expect(fake.profileSwitch).not.toHaveBeenCalled();
    fireEvent.keyDown(work, { key: 'Enter' });
    expect(fake.profileSwitch).toHaveBeenCalledTimes(1);
    expect(fake.profileSwitch).toHaveBeenCalledWith(ID_B);
  });
});

// Badges for servers not in force (issue #2727): words, not colour alone.
describe('badges', () => {
  const withBadges = (badges: ProfileView['badges']): ProfilesView =>
    view([profile(ID_A, 'home', 'ada', true), { ...profile(ID_B, 'work', 'grace', false), ...(badges === undefined ? {} : { badges }) }]);

  it('shows a New messages dot and a separate decisions count, each named in words, with a tooltip', async () => {
    install();
    draw(withBadges({ unread: true, decisions: 2 }));
    await settle();
    const work = entry('work — grace');
    const dot = work.querySelector('.desktop-rail-unread');
    const count = work.querySelector('.desktop-rail-decisions');
    expect(dot?.getAttribute('aria-label')).toBe('New messages');
    expect(dot?.getAttribute('title')).toBe('New messages');
    expect(count?.getAttribute('aria-label')).toBe('2 decisions waiting');
    expect(count?.getAttribute('title')).toBe('2 decisions waiting');
    expect(count?.textContent).toBe('2');
    // Never colour alone: the entry's description says both in words, and
    // the two are different elements (shapes), not one recoloured mark.
    expect(described(work)).toBe(`New messages · 2 decisions waiting · ${signInWords.kept}`);
    expect(dot).not.toBe(count);
    expect(dot?.className).not.toBe(count?.className);
  });

  it.each([
    [1, '1', '1 decision waiting'],
    [9, '9', '9 decisions waiting'],
    [10, '9+', '10 decisions waiting'],
    [250, '9+', '250 decisions waiting'],
  ] as const)('draws %s decisions as %s, named "%s"', async (n, drawn, words) => {
    install();
    draw(withBadges({ unread: false, decisions: n }));
    await settle();
    const work = entry('work — grace');
    const count = work.querySelector('.desktop-rail-decisions');
    expect(count?.textContent).toBe(drawn);
    expect(count?.getAttribute('aria-label')).toBe(words);
    expect(work.querySelector('.desktop-rail-unread')).toBeNull();
    expect(described(work)).toBe(`${words} · ${signInWords.kept}`);
  });

  it('shows nothing when nothing is new, and never on the entry in force', async () => {
    install();
    draw(view([{ ...profile(ID_A, 'home', 'ada', true), badges: { unread: true, decisions: 4 } }, { ...profile(ID_B, 'work', 'grace', false), badges: { unread: false, decisions: 0 } }]));
    await settle();
    for (const name of ['home — ada', 'work — grace']) {
      expect(entry(name).querySelector('.desktop-rail-unread, .desktop-rail-decisions')).toBeNull();
    }
    expect(described(entry('work — grace'))).toBe(signInWords.kept);
  });

  it('says Can’t reach server, and Signed out after the server ended the sign-in', async () => {
    install();
    draw(view([profile(ID_A, 'home', 'ada', true), profile(ID_B, 'work', 'grace', false, 'unreachable'), profile(ID_C, 'club', 'lin', false, 'ended')]));
    await settle();
    expect(described(entry('work — grace'))).toBe('Can’t reach server');
    expect(described(entry('club — lin'))).toBe('Signed out');
  });
});
