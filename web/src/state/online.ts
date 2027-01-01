// The browser's word that it is online again, for what waits out a back-off
// after a break: the sockets' Feed and voice (issue #3826).

interface OnlineSource {
  readonly addEventListener?: (type: 'online', listener: () => void) => void;
  readonly removeEventListener?: (type: 'online', listener: () => void) => void;
}

// whenOnline calls back at every `online` event until the function it returns
// is called. The source is replaceable in tests; without a browser event
// source it does nothing.
export function whenOnline(
  tryNow: () => void,
  source: OnlineSource | null = typeof window === 'undefined' ? null : window,
): () => void {
  if (source?.addEventListener === undefined) return () => undefined;
  source.addEventListener('online', tryNow);
  return () => { source.removeEventListener?.('online', tryNow); };
}

// How long after a try made at the event another event makes none: ten in a
// second cost one try. The back-off, short again after that try, goes on
// meanwhile, so a network that comes and goes for long still costs more
// requests than waiting would.
export const onlineEvery = 10_000;

// OnlineTries lets the event end one owner's waits, at most once in
// onlineEvery. It remembers the last time across waits: a listener lives for
// one wait only, and a try that fails at once starts the next.
export class OnlineTries {
  private last: number | null = null;

  constructor(
    private readonly listen: typeof whenOnline = whenOnline,
    private readonly now: () => number = () => performance.now(),
  ) {}

  // wait listens during one wait. The function it returns ends that.
  wait(tryNow: () => void): () => void {
    return this.listen(() => {
      const at = this.now();
      if (this.last !== null && at - this.last < onlineEvery) return;
      this.last = at;
      tryNow();
    });
  }
}
