import { pageHiddenOnPhone } from '../phone';

// The phone browser's rule for a microphone out of sight (issue #2877; for
// private calls, #2869 and ADR-016): when the page is hidden on a phone the
// microphone is muted, and it stays muted when the page shows again until the
// person unmutes. Shared by channel voice and private calls, so that both
// hear the same event and say the same thing. The desktop browser and the
// desktop app never get here: pageHiddenOnPhone is false there.

// hiddenMuteNote is the one line said while that mute lasts.
export const hiddenMuteNote = 'Your microphone was muted when you left this page. Unmute to talk.';

// onPhoneHide calls hidden each time the page is hidden while the phone rules
// apply, read at that moment (phone.ts). Showing the page again calls
// nothing. It returns the function that stops listening.
export function onPhoneHide(hidden: () => void): () => void {
  const onVisibility = () => {
    if (pageHiddenOnPhone()) hidden();
  };
  document.addEventListener('visibilitychange', onVisibility);
  return () => {
    document.removeEventListener('visibilitychange', onVisibility);
  };
}
