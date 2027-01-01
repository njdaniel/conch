// What the DM features share inside one signed-in page: the API, whose ids a
// cache holds (scope), who the viewer is, the inbox, and the drafts. It is not
// the voice client's, and nothing here reads or writes it: opening, switching
// or closing a conversation changes the middle of the page and never the
// voice destination (the voice strip is mounted beside it, untouched).
import { createContext, useContext, useEffect, useLayoutEffect, useMemo, useSyncExternalStore, type ReactNode } from 'react';
import { pruneDmStored } from '../state/draftStore';
import { publishUnread } from '../state/unread';
import { createDmSession, type DmAccessRefusal, type DmApi } from './api';
import { dmDrafts, type DmDrafts } from './drafts';
import { pendingSends, type PendingSends } from './model';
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
  const { dmAccess } = useDmValue(true, scope, me, api);
  return <DmContext.Provider value={dmAccess}>{children}</DmContext.Provider>;
}

const noSubscription = () => () => undefined;
const noRefusal = () => null;

export function useDmValue(capability: boolean | undefined, scope: string, me: number, source?: DmApi) {
  const allowed = capability === true;
  const session = useMemo(() => allowed && source === undefined ? createDmSession() : null, [allowed, source, scope, me]);
  const refusal = useSyncExternalStore(session?.subscribe ?? noSubscription, session?.refusal ?? noRefusal);
  const api = allowed && refusal === null ? session?.api ?? source ?? null : null;
  const inbox = useDmInbox(api, scope);
  // For the desktop app's inbox row of this server (issue #3037): whether
  // any conversation is unread, not which.
  const anyUnread = api === null ? null : inbox.unread > 0;
  useEffect(() => {
    publishUnread('dms', anyUnread);
  }, [anyUnread]);
  useEffect(() => () => {
    publishUnread('dms', null);
  }, []);
  // Text and files share a lifetime. A temporary inbox error can recover;
  // losing DM access or changing sign-in ends the drafts.
  const { status, enabled } = inbox.state;
  // Older servers can omit the capability. Clear only on confirmed loss.
  const lost = capability === false || refusal !== null || status === 'forbidden' || status === 'own_sign_in_required';
  const draftApi = lost || status === 'revoked' ? null : api;
  // The page's sign-in lifecycle owns browser storage for its own API.
  const memory = useMemo(() => draftApi !== null && source === undefined ? { principal: me, scope } : undefined, [draftApi, source, me, scope]);
  const drafts = useMemo(() => dmDrafts(draftApi, memory), [draftApi, memory, scope, me]);
  const sends = useMemo(() => new Map<number, PendingSends>(), [drafts]);
  useLayoutEffect(() => {
    drafts.start();
    for (const owner of sends.values()) owner.start();
    return () => {
      drafts.stop();
      for (const owner of sends.values()) owner.stop();
    };
  }, [drafts, sends]);
  useLayoutEffect(() => {
    if (!enabled) drafts.cancelUploads();
  }, [enabled, drafts]);
  useLayoutEffect(() => {
    if (lost && me > 0 && source === undefined) pruneDmStored(me, scope, () => false);
  }, [lost, me, scope, source]);
  const sendsFor = (conversation: number) => {
    const existing = sends.get(conversation);
    if (existing !== undefined) return existing;
    const owner = pendingSends(memory === undefined ? undefined : { ...memory, conversation });
    sends.set(conversation, owner);
    return owner;
  };
  const dm: DmValue | null = api === null ? null : { api, scope, me, inbox, drafts, sendsFor };
  const dmAccess: DmValue | DmUnavailable = dm ?? refusal ?? 'capability_missing';
  return { dm, dmAccess, selectDm: inbox.select };
}
