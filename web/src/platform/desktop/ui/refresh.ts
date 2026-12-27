// useProfilesRefresh keeps a page's copy of main's profiles view current: it
// asks main for the view when main says the profiles changed, every POLL_MS,
// when the window gets focus, and when it becomes visible again (the tray
// brought it back). Input: where each answer goes, and whether to ask at
// all. Output: none; an answer older than one already applied is dropped,
// and a refused or failed ask changes nothing.
//
// A removal of the active server opens the server list first and deletes the
// profile only once its credential is revoked and its vault entry gone, so
// the list's first read can still hold it (issue #2467). Main says when a
// removal ends, removed or kept (onProfilesChanged, issue #3444), and the ask
// that follows no longer holds it, or holds the line that it was kept.
//
// The poll stays: main changes the view without telling the page in other
// ways too (a sign-in notice, a sign-in state, the storage), and a main older
// than #3444 says nothing.
import { useEffect } from 'react';

import { profilesBridge } from '../access';
import type { ProfilesView } from '../bridge';

export const POLL_MS = 2_000;

export function useProfilesRefresh(apply: (view: ProfilesView) => void, enabled = true): void {
  useEffect(() => {
    if (!enabled) return;
    const b = profilesBridge();
    if (b === undefined) return;
    let live = true;
    let requested = 0;
    let applied = 0;
    const refresh = (): void => {
      const request = ++requested;
      void b.profiles().then(
        (next) => {
          if (live && request > applied) {
            applied = request;
            apply(next);
          }
        },
        () => undefined,
      );
    };
    const onVisibility = (): void => {
      if (document.visibilityState === 'visible') refresh();
    };
    const stop = b.onProfilesChanged?.(refresh);
    const timer = setInterval(refresh, POLL_MS);
    window.addEventListener('focus', refresh);
    document.addEventListener('visibilitychange', onVisibility);
    return () => {
      live = false;
      stop?.();
      clearInterval(timer);
      window.removeEventListener('focus', refresh);
      document.removeEventListener('visibilitychange', onVisibility);
    };
  }, [apply, enabled]);
}
