// What the DM features share inside one signed-in page: the API, whose ids a
// cache holds (scope), who the viewer is, the inbox, and the drafts. It is not
// the voice client's, and nothing here reads or writes it: opening, switching
// or closing a conversation changes the middle of the page and never the
// voice destination (the voice strip is mounted beside it, untouched).
import { createContext, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useSyncExternalStore, type ReactNode } from 'react';
import { useBlocksContext } from '../blocks';
import { pruneDmStored } from '../state/draftStore';
import { publishUnread } from '../state/unread';
import { createDmSession, type DmAccessRefusal, type DmApi } from './api';
import type { DmDrafts } from './drafts';
import type { PendingSends } from './model';
import { useDmDraftOwners, type DmDraftHandoff } from './sessionDrafts';
import { useDmInbox, type Inbox } from './useDmInbox';

export interface DmValue {
  readonly api: DmApi;
  readonly scope: string;
  readonly me: number;
  readonly inbox: Inbox;
  readonly drafts: DmDrafts;
  readonly sendsFor: (conversation: number) => PendingSends;
}

export type DmUnavailable = DmAccessRefusal | 'capability_missing';

export const DmContext = createContext<DmValue | DmUnavailable | null>(null);
export const DmOpened = createContext<((opener: HTMLElement) => void) | null>(null);

// The missed-call entries the server still holds for this sign-in, by
// conversation (issue #2881): an open conversation that has one sends a read
// mark, which ends it, and says so through marked.
export interface DmMissedCallMarks {
  readonly pending: ReadonlyMap<number, string>;
  readonly marked: (conversation: number, entry: string) => void;
}

export const DmMissedCalls = createContext<DmMissedCallMarks | null>(null);

// Only the inbox reads the reason directly. DM actions require an active API.
export function useDm(): DmValue | null {
  const dm = useContext(DmContext);
  return typeof dm === 'string' ? null : dm;
}

export function DmProvider({ scope, me, api, children }: { readonly scope: string; readonly me: number; readonly api?: DmApi; readonly children: ReactNode }) {
  const { blocked } = useBlocksContext();
  const { dmAccess } = useDmValue(true, scope, me, api, undefined, blocked);
  return <DmContext.Provider value={dmAccess}>{children}</DmContext.Provider>;
}

const noSubscription = () => () => undefined;
const noRefusal = () => null;

export function useDmValue(capability: boolean | undefined, scope: string, me: number, source?: DmApi, handoff?: DmDraftHandoff, blocked?: ReadonlySet<number>) {
  const allowed = capability === true;
  const session = useMemo(() => allowed && source === undefined ? createDmSession() : null, [allowed, source, scope, me]);
  const refusal = useSyncExternalStore(session?.subscribe ?? noSubscription, session?.refusal ?? noRefusal);
  const api = allowed && refusal !== 'own_sign_in_required' ? session?.api ?? source ?? null : null;
  const cancelSends = useMemo(() => ({ current: null as (() => void) | null }), [api, scope]);
  const cancelWaiting = useCallback(() => { cancelSends.current?.(); }, [cancelSends]);
  const inbox = useDmInbox(api, scope, refusal === 'forbidden', cancelWaiting);
  const { status, enabled } = inbox.state;
  const suspended = refusal === 'forbidden' || status === 'forbidden';
  // For the desktop app's inbox row of this server (issue #3037): whether
  // any conversation is unread, not which.
  const anyUnread = api === null || suspended ? null : inbox.unread > 0;
  useEffect(() => {
    publishUnread('dms', anyUnread);
  }, [anyUnread]);
  useEffect(() => () => {
    publishUnread('dms', null);
  }, []);
  // A route refusal hides the inbox and transcript while the same sign-in
  // checks access again. Confirmed loss still ends the drafts.
  const lost = capability === false || refusal === 'own_sign_in_required' || status === 'own_sign_in_required';
  // With a handoff, let the page take the drafts when the 401 ends the sign-in.
  const draftApi = lost || (status === 'revoked' && handoff === undefined) ? null : api;
  // The page's sign-in lifecycle owns browser storage for its own API.
  const memory = useMemo(() => draftApi !== null && source === undefined ? { principal: me, scope } : undefined, [draftApi, source, me, scope]);
  const owners = useDmDraftOwners(draftApi, memory, scope, me, lost, handoff);
  const { drafts, sendsFor } = owners;
  useLayoutEffect(() => {
    cancelSends.current = owners.cancelWaiting;
    return () => { cancelSends.current = null; };
  }, [owners, cancelSends]);
  useLayoutEffect(() => {
    if (blocked !== undefined) owners.cancelWaiting(blocked);
  }, [owners, blocked]);
  useLayoutEffect(() => {
    if (!enabled || suspended) drafts.cancelUploads();
    if (!enabled || suspended || status === 'revoked') owners.cancelWaiting();
  }, [enabled, suspended, status, drafts, owners]);
  useLayoutEffect(() => {
    if (lost && me > 0 && source === undefined) pruneDmStored(me, scope, () => false);
  }, [lost, me, scope, source]);
  const dm: DmValue | null = api === null || suspended ? null : { api, scope, me, inbox, drafts, sendsFor };
  const dmAccess: DmValue | DmUnavailable = dm ?? refusal ?? (suspended ? 'forbidden' : 'capability_missing');
  return { dm, dmAccess, selectDm: inbox.select };
}
