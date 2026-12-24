// A message's actions menu (issue #845, docs/design/message-editing.md §13.1):
// one menu, opened four ways. A visible "More actions" (⋯) button, Enter or
// Space on it when focused, right-click on the message, and a long press on
// a touch screen. Escape and Tab close it, and Escape puts focus back on the
// button; an outside press closes it where the press was; choosing an item
// closes it and hands over to the item.
//
// It is kept small and free of any one message's business so that the
// permission-aware context menu of issue #972 can adopt it: the caller says
// which items there are (only those the person may use), and an item list
// that is empty draws nothing at all.
import { Fragment, useEffect, useId, useLayoutEffect, useRef, type KeyboardEvent, type RefObject, type TouchEvent } from 'react';

export interface MenuItem {
  // Unique within the menu.
  readonly key: string;
  readonly label: string;
  readonly onSelect: () => void;
  // Shown, and announced, as unavailable for now (a request is pending);
  // choosing it does nothing and leaves the menu open. Absent means usable.
  readonly disabled?: boolean;
  // Why it is unavailable, shown under it and announced with it.
  readonly reason?: string;
}

// How long a finger rests on a message before its menu opens.
export const longPressMs = 500;

// How far a finger may move during a long press, in CSS pixels, before it is
// taken for a scroll.
const slop = 10;

export function ActionsMenu({
  label,
  items,
  open,
  onOpenChange,
  button,
  scrollBoundary,
  placement,
}: {
  // The button's and the menu's accessible name ("More actions for ada's message, 21:38").
  readonly label: string;
  readonly items: readonly MenuItem[];
  readonly open: boolean;
  readonly onOpenChange: (open: boolean) => void;
  readonly button: RefObject<HTMLButtonElement | null>;
  readonly scrollBoundary?: RefObject<HTMLElement | null>;
  // 'chat' is a message's menu in a conversation (chat translation design
  // §6.3): bounded so it never runs off a short screen. Channel, member and
  // admin menus leave it out and keep their layout.
  readonly placement?: 'chat';
}) {
  const menu = useRef<HTMLDivElement>(null);
  const id = useId();
  const change = useRef(onOpenChange);
  change.current = onOpenChange;
  const chat = placement === 'chat';

  // On opening, the first item has focus (the menu button pattern).
  useLayoutEffect(() => {
    const popup = menu.current;
    if (!open || popup === null) return;
    if (!chat) {
      const scroller = scrollBoundary?.current;
      const anchor = popup.parentElement?.getBoundingClientRect();
      if (scroller != null && anchor !== undefined) {
        const boundary = scroller.getBoundingClientRect();
        const above = anchor.top - Math.max(boundary.top, 0);
        const below = Math.min(boundary.bottom, document.documentElement.clientHeight) - anchor.bottom;
        popup.classList.toggle('opens-up', below < popup.offsetHeight && above > below);
      }
    }
    // A chat menu is placed first and focused by the effect below, so the
    // focus never lands on an item of a menu not yet bounded.
    if (!chat) popup.querySelector<HTMLElement>('[role="menuitem"]')?.focus();
  }, [open, scrollBoundary, chat]);

  // A chat menu is measured on opening, again whenever its items change while
  // open (a translation arriving turns Translate into Show original), and when
  // the viewport changes. It is placed before anything in it has focus; then
  // focus goes to the first item on opening, stays on the item with the same
  // key while open, or goes to the first if that one went.
  const signature = items.map((item) => `${item.key}:${item.label}:${item.disabled === true ? '1' : '0'}`).join('|');
  const focusedKey = useRef<string | null>(null);
  useLayoutEffect(() => {
    const popup = menu.current;
    if (!open || popup === null || !chat) return;
    const place = () => { placeChatMenu(popup, scrollBoundary?.current ?? null); };
    place();
    if (!popup.contains(document.activeElement)) {
      const held = focusedKey.current;
      const same = held === null ? undefined : Array.from(popup.querySelectorAll<HTMLElement>('[role="menuitem"]')).find((entry) => entry.dataset.key === held);
      const to = same ?? popup.querySelector<HTMLElement>('[role="menuitem"]');
      to?.focus();
      reveal(to);
    }
    const viewport = window.visualViewport;
    window.addEventListener('resize', place);
    viewport?.addEventListener('resize', place);
    viewport?.addEventListener('scroll', place);
    return () => {
      window.removeEventListener('resize', place);
      viewport?.removeEventListener('resize', place);
      viewport?.removeEventListener('scroll', place);
    };
  }, [open, chat, signature, scrollBoundary]);
  // A closed menu forgets its focused item: the next opening starts at the top.
  useEffect(() => {
    if (!open) focusedKey.current = null;
  }, [open]);

  // A press anywhere but the menu and its button closes it. Focus stays where
  // the press put it.
  useEffect(() => {
    if (!open) return;
    const outside = (event: Event) => {
      const target = event.target;
      if (target instanceof Node && (menu.current?.contains(target) === true || button.current?.contains(target) === true)) return;
      change.current(false);
    };
    document.addEventListener('pointerdown', outside);
    document.addEventListener('mousedown', outside);
    document.addEventListener('touchstart', outside);
    return () => {
      document.removeEventListener('pointerdown', outside);
      document.removeEventListener('mousedown', outside);
      document.removeEventListener('touchstart', outside);
    };
  }, [open, button]);

  if (items.length === 0) return null;

  function key(event: KeyboardEvent<HTMLDivElement>) {
    if (event.nativeEvent.isComposing) return;
    const entries = Array.from(menu.current?.querySelectorAll<HTMLElement>('[role="menuitem"]') ?? []);
    const at = entries.findIndex((entry) => entry === document.activeElement);
    let to: number | null = null;
    switch (event.key) {
      case 'Escape':
        event.preventDefault();
        event.stopPropagation();
        onOpenChange(false);
        button.current?.focus();
        return;
      case 'Tab':
        onOpenChange(false);
        return;
      case 'ArrowDown':
        to = at + 1 >= entries.length ? 0 : at + 1;
        break;
      case 'ArrowUp':
        to = at <= 0 ? entries.length - 1 : at - 1;
        break;
      case 'Home':
        to = 0;
        break;
      case 'End':
        to = entries.length - 1;
        break;
      default:
        return;
    }
    event.preventDefault();
    entries[to]?.focus();
    // A bounded menu scrolls: the item keys move to stays in view. Other
    // menus are drawn whole and leave the page where it is.
    if (chat) reveal(entries[to]);
  }

  return (
    <span className="message-menu">
      <button
        ref={button}
        type="button"
        className="more-actions"
        aria-label={label}
        aria-haspopup="menu"
        aria-expanded={open}
        {...(open ? { 'aria-controls': id } : {})}
        onClick={() => {
          onOpenChange(!open);
        }}
      >
        <span aria-hidden="true">⋯</span>
      </button>
      {open ? (
        <div
          ref={menu}
          id={id}
          role="menu"
          aria-label={label}
          className={chat ? 'actions-menu chat' : 'actions-menu'}
          onKeyDown={key}
          onFocus={(event) => {
            const at = event.target instanceof HTMLElement ? event.target.dataset.key : undefined;
            if (at !== undefined) focusedKey.current = at;
          }}
        >
          {items.map((item) => (
            <Fragment key={item.key}>
              <button
                type="button"
                role="menuitem"
                data-key={item.key}
                tabIndex={-1}
                {...(item.disabled === true ? { 'aria-disabled': true } : {})}
                {...(item.reason === undefined ? {} : { 'aria-describedby': `${id}-${item.key}-reason` })}
                onClick={() => {
                  if (item.disabled === true) return;
                  onOpenChange(false);
                  item.onSelect();
                }}
              >
                {item.label}
              </button>
              {item.reason === undefined ? null : (
                <span id={`${id}-${item.key}-reason`} className="menu-reason" role="presentation">
                  {item.reason}
                </span>
              )}
            </Fragment>
          ))}
        </div>
      ) : null}
    </span>
  );
}

// reveal scrolls a bounded menu's item into view. jsdom has no scrollIntoView.
function reveal(entry: HTMLElement | null | undefined): void {
  (entry as { scrollIntoView?: (options: ScrollIntoViewOptions) => void } | null | undefined)?.scrollIntoView?.({ block: 'nearest' });
}

// The gap kept between a chat menu and what bounds it, in CSS pixels.
const chatGap = 8;

// composerFor is the composer of the conversation a chat menu is in: the
// nearest one up its ancestors that is laid out, not counting one inside a
// thread drawn under another message, and not one that is hidden (the
// conversation behind an open search or agent detail has no box at all). The
// walk stops at the menu's own view, the first ancestor with a laid-out
// composer, so a menu never measures against another view's.
function composerFor(popup: HTMLElement): HTMLElement | null {
  for (let at = popup.parentElement; at !== null; at = at.parentElement) {
    const found = Array.from(at.querySelectorAll<HTMLElement>('form.composer')).find((form) => {
      const slot = form.closest('.thread-slot');
      if (slot !== null && !slot.contains(popup)) return false;
      if (form.closest('[hidden]') !== null) return false;
      const box = form.getBoundingClientRect();
      return box.width > 0 || box.height > 0;
    });
    if (found !== undefined) return found;
  }
  return null;
}

// placeChatMenu bounds a chat menu (design §6.3). Below 700 px wide it is a
// sheet anchored directly above the composer (and the phone's view tabs), no taller than the visible
// space above it less the top safe area (CSS) and a gap, scrolling inside, so
// the composer stays visible and usable. Wider, it opens on the side with
// more room when the room below is short, and is no taller than that side.
// The numbers go to custom properties, which the stylesheet reads: no inline
// style attribute (script-src and style-src 'self').
export function placeChatMenu(popup: HTMLElement, boundary: HTMLElement | null): void {
  const viewport = window.visualViewport;
  const layoutHeight = window.innerHeight || document.documentElement.clientHeight;
  const viewTop = viewport?.offsetTop ?? 0;
  const viewBottom = viewTop + (viewport?.height ?? layoutHeight);
  const narrow = typeof window.matchMedia === 'function' && window.matchMedia('(max-width: 699px)').matches;
  popup.classList.toggle('chat-sheet', narrow);
  if (narrow) {
    popup.classList.remove('opens-up');
    const composer = composerFor(popup);
    const top = composer?.getBoundingClientRect().top;
    // The phone's view tabs sit at the bottom of the screen; with very large
    // text the composer can reach under them, and the sheet stays above both.
    const tabs = document.querySelector<HTMLElement>('nav.phone-nav')?.getBoundingClientRect();
    const tabsTop = tabs !== undefined && tabs.height > 0 && tabs.top > (viewTop + viewBottom) / 2 ? tabs.top : viewBottom;
    const edge = Math.min(top === undefined ? viewBottom : top, viewBottom, tabsTop);
    popup.style.setProperty('--chat-menu-bottom', `${String(Math.max(0, layoutHeight - edge))}px`);
    popup.style.setProperty('--chat-menu-room', `${String(Math.max(0, edge - viewTop - chatGap))}px`);
    return;
  }
  const anchor = popup.parentElement?.getBoundingClientRect();
  if (anchor === undefined) return;
  const scroller = boundary ?? popup.closest<HTMLElement>('[role="log"]');
  const box = scroller?.getBoundingClientRect();
  const above = anchor.top - Math.max(box?.top ?? 0, viewTop);
  const below = Math.min(box?.bottom ?? viewBottom, viewBottom) - anchor.bottom;
  // Measured at its natural height: the bound is lifted first.
  popup.style.removeProperty('--chat-menu-room');
  const up = below < popup.scrollHeight && above > below;
  popup.classList.toggle('opens-up', up);
  popup.style.setProperty('--chat-menu-room', `${String(Math.max(0, (up ? above : below) - chatGap))}px`);
}

// useOpeners gives a message the other two ways in: right-click, with the
// browser's own menu suppressed on that message only (and never over a text
// box, a link or an image, whose own menus people use), and a long press.
// Android opens the context menu on a long press itself; iOS does not, so
// the timer is the way there. Both only ever open.
//
// A press inside a dialog is left alone by default, so a dialog's own content
// keeps the browser's menu. A row that is itself drawn inside a dialog (the
// console's Channels section, in the Settings drawer, issue #1021) opts in
// with `insideDialog`; a press in a text box, a link, an image or the menu is
// still left alone. The row selector keeps a thread's message events within
// that message when its list is drawn inside the channel's root row.
export function useOpeners(enabled: boolean, open: () => void, options: { readonly insideDialog?: boolean; readonly skip?: string; readonly row?: string } = {}) {
  const timer = useRef<number | null>(null);
  const start = useRef<{ readonly x: number; readonly y: number } | null>(null);
  useEffect(() => () => {
    if (timer.current !== null) window.clearTimeout(timer.current);
  }, []);
  const cancel = () => {
    if (timer.current !== null) window.clearTimeout(timer.current);
    timer.current = null;
    start.current = null;
  };
  const base = options.insideDialog === true ? 'textarea, input, a, img, [role="menu"]' : 'textarea, input, a, img, [role="menu"], [role="dialog"]';
  const skipped = options.skip === undefined ? base : `${base}, ${options.skip}`;
  const own = (target: EventTarget, current: EventTarget) => !(target instanceof Element && (
    target.closest(skipped) !== null || (options.row !== undefined && target.closest(options.row) !== current)
  ));
  if (!enabled) return {};
  return {
    onContextMenu: (event: { readonly target: EventTarget; readonly currentTarget: EventTarget; preventDefault: () => void }) => {
      if (!own(event.target, event.currentTarget)) return;
      event.preventDefault();
      cancel();
      open();
    },
    onTouchStart: (event: TouchEvent) => {
      const touch = event.touches[0];
      if (event.touches.length !== 1 || touch === undefined || !own(event.target, event.currentTarget)) return;
      cancel();
      start.current = { x: touch.clientX, y: touch.clientY };
      timer.current = window.setTimeout(() => {
        timer.current = null;
        start.current = null;
        open();
      }, longPressMs);
    },
    onTouchMove: (event: TouchEvent) => {
      const touch = event.touches[0];
      const from = start.current;
      if (touch === undefined || from === null) return;
      if (Math.abs(touch.clientX - from.x) > slop || Math.abs(touch.clientY - from.y) > slop) cancel();
    },
    onTouchEnd: cancel,
    onTouchCancel: cancel,
  };
}
