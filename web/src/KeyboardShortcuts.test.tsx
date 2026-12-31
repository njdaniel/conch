// The shortcut sheet and its helpers (issue #2721): every row comes from the
// constants the handlers match against, named for the platform.
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { formattingControls } from './Composer';
import { ariaShortcut, KeyboardShortcuts, matchesShortcut, messageShortcuts, navigationShortcuts, shortcutLabel, type Shortcut } from './KeyboardShortcuts';
import { yourTalkKey } from './voice/native/words';

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const key = (k: string, mods: { ctrlKey?: boolean; metaKey?: boolean; altKey?: boolean; shiftKey?: boolean } = {}) => ({
  key: k, ctrlKey: false, metaKey: false, altKey: false, shiftKey: false, ...mods,
});

describe('matchesShortcut', () => {
  const help = navigationShortcuts.help.shortcut;
  const next = navigationShortcuts.nextRegion.shortcut;
  const previous = navigationShortcuts.previousRegion.shortcut;
  const bold: Shortcut = { primary: true, key: 'B' };
  it.each([
    ['Ctrl+/', help, key('/', { ctrlKey: true }), true],
    ['Cmd+/', help, key('/', { metaKey: true }), true],
    // Shift+7 types "/" on a German keyboard.
    ['Ctrl+Shift+/ (a layout that needs Shift)', help, key('/', { ctrlKey: true, shiftKey: true }), true],
    // AltGr reads as Ctrl+Alt: a character typed with it is not a shortcut.
    ['AltGr+/', help, key('/', { ctrlKey: true, altKey: true }), false],
    ['a plain /', help, key('/'), false],
    ['F6', next, key('F6'), true],
    ['Shift+F6 is not F6', next, key('F6', { shiftKey: true }), false],
    ['Shift+F6', previous, key('F6', { shiftKey: true }), true],
    ['Ctrl+F6', next, key('F6', { ctrlKey: true }), false],
    ['Ctrl+B', bold, key('b', { ctrlKey: true }), true],
    ['Ctrl+Shift+B is not Ctrl+B', bold, key('B', { ctrlKey: true, shiftKey: true }), false],
  ] as const)('%s', (_name, shortcut, event, want) => {
    expect(matchesShortcut(event, shortcut)).toBe(want);
  });
});

describe('shortcut names', () => {
  it.each([
    [navigationShortcuts.help.shortcut, 'Ctrl+/', '⌘/', 'Control+/ Meta+/'],
    [navigationShortcuts.nextUnread.shortcut, 'Alt+Shift+Down', '⌥⇧↓', 'Alt+Shift+ArrowDown'],
    [navigationShortcuts.previousRegion.shortcut, 'Shift+F6', '⇧F6', 'Shift+F6'],
    [messageShortcuts.editLast.shortcut, 'Up', '↑', 'ArrowUp'],
  ] as const)('%o', (shortcut, other, mac, aria) => {
    expect(shortcutLabel(shortcut, false)).toBe(other);
    expect(shortcutLabel(shortcut, true)).toBe(mac);
    expect(ariaShortcut(shortcut)).toBe(aria);
  });
});

describe('the sheet', () => {
  function sheet(platformName: string, { talkKey, desktop = false }: { talkKey?: string; desktop?: boolean } = {}) {
    vi.spyOn(navigator, 'platform', 'get').mockReturnValue(platformName);
    const onClose = vi.fn();
    render(<KeyboardShortcuts formatting={formattingControls} talkKey={talkKey} desktop={desktop} onClose={onClose} />);
    const dialog = screen.getByRole('dialog', { name: 'Keyboard shortcuts' });
    const rows = (group: string) => within(within(dialog).getByRole('region', { name: group })).getAllByRole('term')
      .map((term) => [term.textContent, term.nextElementSibling?.textContent]);
    return { dialog, rows, onClose };
  }

  it.each([['Linux x86_64', false], ['MacIntel', true]] as const)('lists every shortcut constant on %s', (platformName, mac) => {
    const { rows } = sheet(platformName);
    const named = (list: readonly { readonly label: string; readonly shortcut?: Shortcut }[]) =>
      list.flatMap(({ label, shortcut }) => shortcut === undefined ? [] : [[label, shortcutLabel(shortcut, mac)]]);
    expect(rows('Navigation')).toEqual(named(Object.values(navigationShortcuts)));
    expect(rows('Messages')).toEqual(named(Object.values(messageShortcuts)));
    // The composer's own controls: the four with keys, none without.
    expect(rows('Formatting')).toEqual(named(formattingControls));
    expect(rows('Formatting')).toHaveLength(4);
    expect(screen.queryByRole('region', { name: 'Servers' })).toBeNull();
  });

  it('shows the talk key, or that none is set', () => {
    expect(sheet('Linux x86_64').rows('Voice')).toEqual([['Hold to talk', 'not set']]);
    cleanup();
    expect(sheet('Linux x86_64', { talkKey: 'Mouse 4' }).rows('Voice')).toEqual([['Hold to talk', 'Mouse 4']]);
    cleanup();
    const unnamed = sheet('Linux x86_64', { talkKey: yourTalkKey });
    expect(unnamed.rows('Voice')).toEqual([['Hold to talk', 'your talk key']]);
    expect(within(unnamed.dialog).getByText('your talk key').tagName).toBe('DD');
  });

  it('lists the server rail keys in the desktop app', () => {
    expect(sheet('MacIntel', { desktop: true }).rows('Servers')).toEqual([
      ['Switch to server 1–9', '⌘1…9'],
      ['Previous server', '⌘⇧↑'],
      ['Next server', '⌘⇧↓'],
    ]);
  });

  it('keeps focus between Close and the list, and closes on Escape or Ctrl+/', () => {
    const { dialog, onClose } = sheet('Linux x86_64');
    const close = within(dialog).getByRole('button', { name: 'Close' });
    const list = within(dialog).getByRole('region', { name: 'Shortcut list' });
    expect(document.activeElement).toBe(close);
    fireEvent.keyDown(close, { key: 'Tab' });
    expect(document.activeElement).toBe(list);
    fireEvent.keyDown(list, { key: 'Tab' });
    expect(document.activeElement).toBe(close);
    fireEvent.keyDown(close, { key: 'Tab', shiftKey: true });
    expect(document.activeElement).toBe(list);
    fireEvent.keyDown(list, { key: 'Tab', shiftKey: true });
    expect(document.activeElement).toBe(close);
    fireEvent.keyDown(close, { key: 'Escape', isComposing: true });
    expect(onClose).not.toHaveBeenCalled();
    fireEvent.keyDown(close, { key: 'Escape' });
    fireEvent.keyDown(close, { key: '/', ctrlKey: true });
    expect(onClose).toHaveBeenCalledTimes(2);
  });
});
