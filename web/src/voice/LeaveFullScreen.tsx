// The button that leaves full screen (#3661): inside the frame that is full
// screen, because the Full screen button is outside it and can't be reached
// then. The desktop app shows no "press Esc" hint of its own, as a browser
// does, so this is also what tells the person about Escape.
//
// It also keeps the keyboard's place (#3724). Chromium lets go of a focus that
// is outside the frame a moment after full screen starts, and of one inside as
// it ends. So Tab goes round the frame's own controls, this button first, and
// the Full screen button gets the focus back.
import { useEffect, useLayoutEffect, useRef, useState, type RefObject } from 'react';
import { Glyph } from '../Icons';

// How long the button stays after the last pointer move, press or key.
export const leaveIdleMs = 3000;

// The controls Tab stops at in the frame, in their order. app.css hides all but
// this button there today (Tap to play sound, for one); a hidden one is no stop.
function stops(frame: HTMLElement): HTMLElement[] {
  const shown = (el: Element): boolean => {
    for (let at: Element | null = el; at !== null && at !== frame; at = at.parentElement) if (getComputedStyle(at).display === 'none') return false;
    return getComputedStyle(el).visibility !== 'hidden';
  };
  return [...frame.querySelectorAll<HTMLElement>('button, input, select, textarea, a[href], [tabindex]')].filter((el) => el.tabIndex >= 0 && !el.matches(':disabled') && shown(el));
}

// frame is the element that goes full screen; nothing is drawn while it isn't.
// back is the Full screen button, which has the focus again afterwards.
export function LeaveFullScreen({ frame, back }: { readonly frame: RefObject<HTMLElement | null>; readonly back: RefObject<HTMLElement | null> }) {
  const [full, setFull] = useState(false);
  const [idle, setIdle] = useState(false);
  const timer = useRef<number | undefined>(undefined);
  const button = useRef<HTMLButtonElement>(null);
  // The button is to have the focus as soon as it is drawn.
  const wanted = useRef(false);
  useEffect(() => {
    const wake = () => {
      setIdle(false);
      window.clearTimeout(timer.current);
      timer.current = window.setTimeout(() => { setIdle(true); }, leaveIdleMs);
    };
    const isFull = () => frame.current !== null && document.fullscreenElement === frame.current;
    const take = () => {
      wake();
      setFull(true);
      if (button.current === null) wanted.current = true;
      else button.current.focus();
    };
    let on = false;
    // Whether Tab came after the last click, so while full screen, asked for
    // by that click, was on its way: the control it reached is hidden now.
    let tabbed = false;
    // The control in the frame that has the focus. One that goes while it has
    // it (Tap to play sound, once pressed) would leave the focus on nothing.
    let held: Element | null = null;
    const gone = new MutationObserver(() => {
      if (held === null || held.isConnected) return;
      held = null;
      const at = document.activeElement;
      if (isFull() && (at === null || at === document.body)) take();
    });
    const onFocusIn = (e: FocusEvent) => { held = e.target instanceof Element && (frame.current?.contains(e.target) ?? false) ? e.target : null; };
    const onFocusOut = () => {
      // Taken out of the page, it is no longer connected by then.
      queueMicrotask(() => { if (held?.isConnected === true && held !== document.activeElement) held = null; });
    };
    const onChange = () => {
      const now = isFull();
      setFull(now);
      gone.disconnect();
      if (now && frame.current !== null) gone.observe(frame.current, { childList: true, subtree: true });
      if (now) {
        wake();
        if (tabbed) take();
      } else if (on) {
        wanted.current = false;
        const at = document.activeElement;
        if (at === null || at === document.body || at === button.current) back.current?.focus();
      }
      on = now;
    };
    const onClick = () => { tabbed = false; };
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Tab' || e.ctrlKey || e.altKey || e.metaKey) {
        if (on) wake();
        return;
      }
      tabbed = !isFull();
      if (tabbed) return;
      // Round the frame's controls, both ways, and to this button from
      // anywhere else. The browser's own Tab would look for it before it is
      // drawn (the document is full screen a frame before fullscreenchange
      // says so), or go on behind the picture.
      e.preventDefault();
      const all = frame.current === null ? [] : stops(frame.current);
      const at = all.findIndex((el) => el === document.activeElement);
      const next = at < 0 || button.current === null ? undefined : all[(at + (e.shiftKey ? -1 : 1) + all.length) % all.length];
      if (next === undefined || next === button.current) {
        take();
        return;
      }
      wake();
      next.focus();
    };
    const onPointer = () => { if (on) wake(); };
    document.addEventListener('fullscreenchange', onChange);
    document.addEventListener('click', onClick, true);
    document.addEventListener('keydown', onKey);
    document.addEventListener('pointermove', onPointer);
    document.addEventListener('pointerdown', onPointer);
    document.addEventListener('focusin', onFocusIn);
    document.addEventListener('focusout', onFocusOut);
    return () => {
      gone.disconnect();
      document.removeEventListener('focusin', onFocusIn);
      document.removeEventListener('focusout', onFocusOut);
      document.removeEventListener('fullscreenchange', onChange);
      document.removeEventListener('click', onClick, true);
      document.removeEventListener('keydown', onKey);
      document.removeEventListener('pointermove', onPointer);
      document.removeEventListener('pointerdown', onPointer);
    };
  }, [frame, back]);
  useLayoutEffect(() => {
    if (!full || !wanted.current) return;
    wanted.current = false;
    button.current?.focus();
  }, [full]);
  useEffect(() => () => { window.clearTimeout(timer.current); }, []);
  if (!full) return null;
  return (
    <button ref={button} type="button" className={idle ? 'leave-fullscreen idle' : 'leave-fullscreen'} onClick={() => { void document.exitFullscreen().catch(() => undefined); }}>
      <Glyph name="close" />
      <span>Leave full screen <span className="key">(Esc)</span></span>
    </button>
  );
}
