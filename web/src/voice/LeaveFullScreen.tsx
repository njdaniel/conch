// The button that leaves full screen (#3661): inside the frame that is full
// screen, because the Full screen button is outside it and can't be reached
// then. The desktop app shows no "press Esc" hint of its own, as a browser
// does, so this is also what tells the person about Escape.
import { useEffect, useRef, useState, type RefObject } from 'react';
import { Glyph } from '../Icons';

// How long the button stays after the last pointer move, press or key.
export const leaveIdleMs = 3000;

// frame is the element that goes full screen; nothing is drawn while it isn't.
export function LeaveFullScreen({ frame }: { readonly frame: RefObject<HTMLElement | null> }) {
  const [full, setFull] = useState(false);
  const [idle, setIdle] = useState(false);
  const timer = useRef<number | undefined>(undefined);
  useEffect(() => {
    const wake = () => {
      setIdle(false);
      window.clearTimeout(timer.current);
      timer.current = window.setTimeout(() => { setIdle(true); }, leaveIdleMs);
    };
    const onChange = () => {
      const now = frame.current !== null && document.fullscreenElement === frame.current;
      setFull(now);
      if (now) wake();
    };
    const events = ['pointermove', 'pointerdown', 'keydown'] as const;
    if (full) for (const event of events) document.addEventListener(event, wake);
    document.addEventListener('fullscreenchange', onChange);
    return () => {
      for (const event of events) document.removeEventListener(event, wake);
      document.removeEventListener('fullscreenchange', onChange);
    };
  }, [frame, full]);
  useEffect(() => () => { window.clearTimeout(timer.current); }, []);
  if (!full) return null;
  return (
    <button type="button" className={idle ? 'leave-fullscreen idle' : 'leave-fullscreen'} onClick={() => { void document.exitFullscreen().catch(() => undefined); }}>
      <Glyph name="close" />
      <span>Leave full screen <span className="key">(Esc)</span></span>
    </button>
  );
}
