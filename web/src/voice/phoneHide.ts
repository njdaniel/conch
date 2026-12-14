import { pageHiddenOnPhone } from '../phone';

// The phone browser's rule for a microphone out of sight (issue #2877; for
// private calls, #2869 and ADR-016): when the page is hidden on a phone the
// microphone is muted, and it stays muted when the page shows again until the
// person unmutes. Shared by channel voice and private calls, so that both
// hear the same event and say the same thing. The desktop browser and the
// desktop app never get here.

// hiddenMuteNote is the one line said while that mute lasts; the phone strip,
// which has less room, says hiddenMuteStripNote.
export const hiddenMuteNote = 'Your microphone was muted when you left this page. Unmute to talk.';
export const hiddenMuteStripNote = 'Muted when you left. Unmute to talk.';

// A touch-only device, however wide it is held: the microphone's phone. The
// camera's phone (phone.ts) also counts a narrow window, which for the
// microphone would mute a narrow desktop window on every tab switch.
const touchOnly = '(pointer: coarse) and (hover: none)';

// pageHiddenOnTouch is whether the page is hidden on a touch-only device.
// False where there is no matchMedia (jsdom).
export function pageHiddenOnTouch(): boolean {
  return document.visibilityState === 'hidden' && typeof window.matchMedia === 'function' && window.matchMedia(touchOnly).matches;
}

export interface PhoneHideOptions {
  // Only a touch-only device counts, not a narrow window: the microphone's
  // rule. Without it, the camera's rule (pageHiddenOnPhone).
  readonly touchOnly?: boolean;
}

// onPhoneHide calls hidden each time the page is hidden while the phone rules
// apply, read at that moment. Showing the page again calls nothing. It
// returns the function that stops listening.
export function onPhoneHide(hidden: () => void, options: PhoneHideOptions = {}): () => void {
  const applies = options.touchOnly === true ? pageHiddenOnTouch : pageHiddenOnPhone;
  const onVisibility = () => {
    if (applies()) hidden();
  };
  document.addEventListener('visibilitychange', onVisibility);
  return () => {
    document.removeEventListener('visibilitychange', onVisibility);
  };
}
