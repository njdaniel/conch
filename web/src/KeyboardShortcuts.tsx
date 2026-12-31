// The keyboard shortcut sheet and the shortcuts it lists (issue #2721).
//
// Input: the shortcut constants below, which the handlers themselves match
// against (ChannelNav's navigation keys, the composer's Enter and Up, the
// lobby's Ctrl+/ and F6), the composer's formatting controls, and the talk key
// the person chose. Output: the sheet, a modal dialog drawn into the body, and
// the helpers that match an event and name a shortcut for the platform
// (⌘ / ⌥ / ⇧ on macOS, Ctrl / Alt / Shift elsewhere) and for aria-keyshortcuts.
// It owns no listener of its own beyond the sheet's: what opens it, and where
// focus goes back to, is the lobby's.
import { useId, useLayoutEffect, useRef } from 'react';
import { createPortal } from 'react-dom';
import { Glyph } from './Icons';
import { yourTalkKey } from './voice/native/words';

// One key and its modifiers. primary is Ctrl, or ⌘ on macOS: either one is
// taken on every platform, as Ctrl+K always was.
export interface Shortcut {
  readonly key: string;
  readonly primary?: true;
  readonly alt?: true;
  readonly shift?: true;
}

export interface ShortcutRow {
  readonly label: string;
  readonly shortcut?: Shortcut;
}

export const navigationShortcuts = {
  switcher: { label: 'Find a channel', shortcut: { primary: true, key: 'K' } },
  previousChannel: { label: 'Previous channel', shortcut: { alt: true, key: 'ArrowUp' } },
  nextChannel: { label: 'Next channel', shortcut: { alt: true, key: 'ArrowDown' } },
  previousUnread: { label: 'Previous unread channel', shortcut: { alt: true, shift: true, key: 'ArrowUp' } },
  nextUnread: { label: 'Next unread channel', shortcut: { alt: true, shift: true, key: 'ArrowDown' } },
  nextRegion: { label: 'Next area of the page', shortcut: { key: 'F6' } },
  previousRegion: { label: 'Previous area of the page', shortcut: { shift: true, key: 'F6' } },
  help: { label: 'Keyboard shortcuts', shortcut: { primary: true, key: '/' } },
} as const satisfies Readonly<Record<string, ShortcutRow>>;

export const messageShortcuts = {
  send: { label: 'Send message', shortcut: { key: 'Enter' } },
  lineBreak: { label: 'New line', shortcut: { shift: true, key: 'Enter' } },
  editLast: { label: 'Edit your last message (empty composer)', shortcut: { key: 'ArrowUp' } },
} as const satisfies Readonly<Record<string, ShortcutRow>>;

// The desktop app's server rail (ServerRail, issue #2725): listed only where
// the rail is drawn. Its handler keeps its own stricter platform test.
export const serverShortcuts = {
  switchTo: { label: 'Switch to server 1–9', keys: { primary: true, key: '1' }, last: '9' },
  previous: { label: 'Previous server', shortcut: { primary: true, shift: true, key: 'ArrowUp' } },
  next: { label: 'Next server', shortcut: { primary: true, shift: true, key: 'ArrowDown' } },
} as const;

export function isMac(): boolean {
  return typeof navigator !== 'undefined' && /mac|iphone|ipad/i.test(navigator.platform);
}

// A key that is one printable character other than a letter or digit ("/")
// needs Shift on some layouts (Shift+7 on a German keyboard): Shift is not
// asked about for it. Letters, digits and named keys (Enter, F6) match Shift
// exactly. AltGr reads as Ctrl+Alt, so it never matches a Ctrl shortcut.
function shiftFree(key: string): boolean {
  return key.length === 1 && !/[\p{L}\p{N}]/u.test(key);
}

export function matchesShortcut(event: Pick<KeyboardEvent, 'key' | 'ctrlKey' | 'metaKey' | 'altKey' | 'shiftKey'>, shortcut: Shortcut): boolean {
  return event.key.toLowerCase() === shortcut.key.toLowerCase()
    && (event.ctrlKey || event.metaKey) === (shortcut.primary === true)
    && event.altKey === (shortcut.alt === true)
    && (shiftFree(shortcut.key) || event.shiftKey === (shortcut.shift === true));
}

// The aria-keyshortcuts value: a primary shortcut is offered as both Control
// and Meta, as the handlers take both.
export function ariaShortcut({ key, primary, alt, shift }: Shortcut): string {
  const keys = [...(alt ? ['Alt'] : []), ...(shift ? ['Shift'] : []), key];
  return primary ? ['Control', 'Meta'].map((modifier) => [modifier, ...keys].join('+')).join(' ') : keys.join('+');
}

const arrowLabels: Readonly<Record<string, readonly [string, string]>> = {
  ArrowUp: ['↑', 'Up'],
  ArrowDown: ['↓', 'Down'],
};

// The shortcut as the platform's keyboard names it: ⌘⌥⇧ run together on
// macOS, Ctrl+Alt+Shift+ elsewhere.
export function shortcutLabel({ key, primary, alt, shift }: Shortcut, mac: boolean): string {
  const name = arrowLabels[key]?.[mac ? 0 : 1] ?? key;
  return mac
    ? [primary ? '⌘' : '', alt ? '⌥' : '', shift ? '⇧' : '', name].join('')
    : [...(primary ? ['Ctrl'] : []), ...(alt ? ['Alt'] : []), ...(shift ? ['Shift'] : []), name].join('+');
}

export function KeyboardShortcuts({ formatting, talkKey, desktop = false, onClose }: {
  readonly formatting: readonly ShortcutRow[];
  // The talk key's name ("` (backtick)", "Mouse 4"), yourTalkKey
  // where only its name is unknown, or undefined: not set.
  readonly talkKey: string | undefined;
  // The desktop app's server rail is drawn: its keys are listed.
  readonly desktop?: boolean;
  readonly onClose: () => void;
}) {
  const heading = useId();
  const close = useRef<HTMLButtonElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const mac = isMac();
  useLayoutEffect(() => {
    close.current?.focus();
  }, []);

  const group = (label: string, rows: readonly { readonly label: string; readonly keys: string | undefined }[]) => (
    <section aria-labelledby={`${heading}-${label}`}>
      <h3 id={`${heading}-${label}`}>{label}</h3>
      <dl>
        {rows.map(({ label, keys }) => keys === undefined ? null : (
          <div key={label}><dt>{label}</dt><dd><kbd>{keys}</kbd></dd></div>
        ))}
      </dl>
    </section>
  );
  const named = (rows: readonly ShortcutRow[]) => rows.map(({ label, shortcut }) => ({ label, keys: shortcut === undefined ? undefined : shortcutLabel(shortcut, mac) }));
  const { switchTo } = serverShortcuts;
  const servers = [
    { label: switchTo.label, keys: `${shortcutLabel(switchTo.keys, mac)}…${switchTo.last}` },
    ...named([serverShortcuts.previous, serverShortcuts.next]),
  ];

  return createPortal(
    <div className="switcher-backdrop shortcuts-backdrop" onMouseDown={(event) => {
      if (event.target === event.currentTarget) onClose();
    }}>
      <div className="shortcuts-sheet" role="dialog" aria-modal="true" aria-labelledby={heading} tabIndex={-1} onKeyDown={(event) => {
        if (event.nativeEvent.isComposing) return;
        if (event.key === 'Escape' || matchesShortcut(event, navigationShortcuts.help.shortcut)) {
          // Escape, or the key that opened it, closes it.
          event.preventDefault();
          event.stopPropagation();
          onClose();
        } else if (event.key === 'Tab') {
          // The sheet's two tab stops, Close and the list (so a keyboard can
          // scroll it), take turns in either direction: focus stays inside.
          event.preventDefault();
          (document.activeElement === close.current ? list.current : close.current)?.focus();
        }
      }}>
        <div className="shortcuts-head">
          <h2 id={heading}>{navigationShortcuts.help.label}</h2>
          <button ref={close} type="button" className="icon-button" aria-keyshortcuts="Escape" onClick={onClose}>
            <Glyph name="close" />
            <span className="label">Close</span>
          </button>
        </div>
        <div ref={list} className="shortcuts-list" role="region" aria-label="Shortcut list" tabIndex={0}>
          {group('Navigation', named(Object.values(navigationShortcuts)))}
          {desktop ? group('Servers', servers) : null}
          {group('Messages', named(Object.values(messageShortcuts)))}
          <section aria-labelledby={`${heading}-Voice`}>
            <h3 id={`${heading}-Voice`}>Voice</h3>
            <dl><div><dt>Hold to talk</dt><dd>{talkKey === undefined ? 'not set' : talkKey === yourTalkKey ? talkKey : <kbd>{talkKey}</kbd>}</dd></div></dl>
          </section>
          {group('Formatting', named(formatting))}
        </div>
      </div>
    </div>,
    document.body,
  );
}
