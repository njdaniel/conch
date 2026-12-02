// The talk key and its mouse form, shared by channel voice and private calls:
// one place that decides when a key or side button presses or releases.
// Input: whether each listens, the key's code and the press and release to
// call. Output: none; it owns the window listeners it adds.
import { useEffect } from 'react';
import { isTyping, mouseButtonForTalkKey } from './keys';

interface TalkKeys {
  // The keyboard key listens (a mouse talk key never does).
  readonly keyboard: boolean;
  // The side buttons are taken over: only in a voice session or a call, since
  // out of one they are the browser's Back and Forward.
  readonly mouse: boolean;
  readonly talkKey: string;
  readonly press: () => void;
  readonly release: () => void;
}

export function useTalkKeys({ keyboard, mouse, talkKey, press, release }: TalkKeys): void {
  // The talk key, only while the tab has focus and focus is not in a field.
  useEffect(() => {
    if (!keyboard) return;
    const mouseButton = mouseButtonForTalkKey(talkKey);
    const down = (e: KeyboardEvent) => {
      if (mouseButton !== null || e.code !== talkKey || e.repeat || e.ctrlKey || e.altKey || e.metaKey || isTyping(e.target)) return;
      e.preventDefault();
      press();
    };
    const up = (e: KeyboardEvent) => {
      if (mouseButton === null && e.code === talkKey) release();
    };
    window.addEventListener('keydown', down);
    window.addEventListener('keyup', up);
    return () => {
      // A key held while the key, capture or sign-in changes would never see
      // its keyup here: let go of it.
      release();
      window.removeEventListener('keydown', down);
      window.removeEventListener('keyup', up);
    };
  }, [keyboard, talkKey, press, release]);

  useEffect(() => {
    if (!mouse) return;
    const button = mouseButtonForTalkKey(talkKey);
    if (button === null) return;
    const down = (e: MouseEvent) => {
      if (e.button !== button || isTyping(e.target)) return;
      e.preventDefault();
      press();
    };
    const up = (e: MouseEvent) => {
      if (e.button !== button) return;
      e.preventDefault();
      release();
    };
    const auxiliary = (e: MouseEvent) => {
      if (e.button === button) e.preventDefault();
    };
    window.addEventListener('mousedown', down);
    window.addEventListener('mouseup', up);
    window.addEventListener('auxclick', auxiliary);
    return () => {
      release();
      window.removeEventListener('mousedown', down);
      window.removeEventListener('mouseup', up);
      window.removeEventListener('auxclick', auxiliary);
    };
  }, [mouse, talkKey, press, release]);
}
