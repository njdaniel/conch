import { createContext, useContext, useEffect, useLayoutEffect } from 'react';

export const PageRecovery = createContext<{
  readonly ready: () => void;
  readonly watchScreenShare: (sharing: () => boolean) => () => void;
} | null>(null);

// Clear the crash count after ten seconds on a working page.
export function usePageReady(ready: boolean): void {
  const recovery = useContext(PageRecovery);
  useEffect(() => {
    if (!ready || recovery === null) return;
    const timer = window.setTimeout(recovery.ready, 10_000);
    return () => { window.clearTimeout(timer); };
  }, [ready, recovery]);
}

export function useRecoveryScreenShare(sharing: () => boolean): void {
  const recovery = useContext(PageRecovery);
  useLayoutEffect(() => recovery?.watchScreenShare(sharing), [recovery, sharing]);
}
