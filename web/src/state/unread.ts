// What waits in the signed-in page, published for what the page draws
// outside the lobby: the desktop app's inbox shows it on the active server's
// row (issue #3037), from the live client and not from main's poll. It holds
// only whether anything is unread and how many approvals wait for the
// person's decision, never what. Writers: the channel list's counts (Lobby),
// the DM inbox's (useDmValue) and the open approvals poll
// (useOpenApprovals). It imports nothing of the API, so the desktop shell
// can read it without loading the client's request layer.
import { useSyncExternalStore } from 'react';

export type UnreadSource = 'channels' | 'dms';

// null: not known (no session mounted, or nothing read yet).
export interface Waiting {
  readonly unread: boolean | null;
  readonly decisions: number | null;
}

const parts = new Map<UnreadSource, boolean>();
let published: Waiting = { unread: null, decisions: null };
const listeners = new Set<() => void>();

function set(next: Waiting): void {
  if (next.unread === published.unread && next.decisions === published.decisions) return;
  published = next;
  for (const l of listeners) l();
}

// publishUnread records one part's answer; null when that part unmounts.
export function publishUnread(source: UnreadSource, unread: boolean | null): void {
  if (unread === null) parts.delete(source);
  else parts.set(source, unread);
  set({ ...published, unread: parts.size === 0 ? null : [...parts.values()].some(Boolean) });
}

// publishDecisions records how many approvals wait for the person's
// decision; null when none have been read.
export function publishDecisions(decisions: number | null): void {
  set({ ...published, decisions });
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

// What is published now, outside React (tests).
export function waitingNow(): Waiting {
  return published;
}

export function usePublishedWaiting(): Waiting {
  return useSyncExternalStore(subscribe, () => published, () => published);
}
