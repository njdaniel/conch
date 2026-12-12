// The status line's connection state. Wording follows the TUI's. Until the
// live feed exists (#281) it follows the REST calls: reaching the server is
// Connected, a call that gets no answer is Reconnecting.
import { useSyncExternalStore } from 'react';

export type ConnectionState = 'connecting' | 'connected' | 'reconnecting' | 'signedOut';

export type ConnectionAction =
  | { readonly type: 'started' }
  | { readonly type: 'reached' }
  | { readonly type: 'lost' }
  | { readonly type: 'closed' };

export function connectionReducer(state: ConnectionState, action: ConnectionAction): ConnectionState {
  switch (action.type) {
    case 'started':
      return 'connecting';
    case 'reached':
      return state === 'signedOut' ? state : 'connected';
    case 'lost':
      return state === 'signedOut' ? state : 'reconnecting';
    case 'closed':
      return 'signedOut';
  }
}

const labels: Record<ConnectionState, string> = {
  connecting: 'Connecting',
  connected: 'Connected',
  reconnecting: 'Reconnecting',
  signedOut: 'Signed out',
};

export function connectionLabel(state: ConnectionState): string {
  return labels[state];
}

// The lobby's connection state, published for what the page draws outside the
// lobby: the desktop app's server rail shows it on the active server's entry
// (issue #2725, UX-05). The session is the one writer; null when no session
// is mounted.
let published: ConnectionState | null = null;
const listeners = new Set<() => void>();

export function publishConnection(state: ConnectionState | null): void {
  if (published === state) return;
  published = state;
  for (const l of listeners) l();
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function usePublishedConnection(): ConnectionState | null {
  return useSyncExternalStore(subscribe, () => published, () => null);
}
