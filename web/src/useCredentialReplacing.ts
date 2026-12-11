import { useSyncExternalStore } from 'react';
import { credentialReplacing, onCredentialReplacing } from './api';

const subscribe = (changed: () => void) => onCredentialReplacing(changed);

// useCredentialReplacing is whether a password change (any write that may
// replace this page's credential) is out and not yet answered. Ending this
// browser's own sign-in waits for it, not to revoke a credential nobody
// named (issue #2706).
export function useCredentialReplacing(): boolean {
  return useSyncExternalStore(subscribe, credentialReplacing);
}

// Why ending this browser's own sign-in waits meanwhile.
export const passwordChangeWait = 'Your password is being changed. Wait for it to finish.';
