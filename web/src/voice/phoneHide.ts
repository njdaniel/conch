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

// The microphone's phone is a touch device, told two ways, either enough:
//   - a touch-only device, however wide it is held;
//   - touch points on a small screen (its short side under 700 px): some
//     phone browsers misreport hover or the pointer (older Android Chrome
//     and OEM builds, Firefox for Android with a stylus), and must not fail
//     open. The screen, not the window, so that a phone in landscape or
//     asking for the desktop site still counts.
// A mouse-only narrow desktop window is neither (it has no touch points, and
// a desktop screen is wider), so it is not muted on every tab switch. The
// camera's phone (phone.ts) counts any narrow window.
const touchOnly = '(pointer: coarse) and (hover: none)';
const smallScreen = 700;

// onTouchPhone is whether the microphone's phone rule applies now. False
// where there is no matchMedia (jsdom).
export function onTouchPhone(): boolean {
  if (typeof window.matchMedia !== 'function') return false;
  if (window.matchMedia(touchOnly).matches) return true;
  return navigator.maxTouchPoints > 0 && Math.min(window.screen.width, window.screen.height) < smallScreen;
}

// pageHiddenOnTouchPhone is whether the page is hidden and the microphone's
// phone rule applies.
export function pageHiddenOnTouchPhone(): boolean {
  return document.visibilityState === 'hidden' && onTouchPhone();
}

export interface PhoneHideOptions {
  // The microphone's rule (onTouchPhone) rather than the camera's
  // (pageHiddenOnPhone).
  readonly touch?: boolean;
  // Called each time the page shows again, whatever the device.
  readonly shown?: () => void;
}

// onPhoneHide calls hidden each time the page is hidden while the phone rule
// applies, read at that moment. It returns the function that stops
// listening.
export function onPhoneHide(hidden: () => void, options: PhoneHideOptions = {}): () => void {
  const applies = options.touch === true ? pageHiddenOnTouchPhone : pageHiddenOnPhone;
  const onVisibility = () => {
    if (applies()) hidden();
    else if (document.visibilityState === 'visible') options.shown?.();
  };
  document.addEventListener('visibilitychange', onVisibility);
  return () => {
    document.removeEventListener('visibilitychange', onVisibility);
  };
}
