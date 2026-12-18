// What the DM features share inside one signed-in page: the API, whose ids a
// cache holds (scope), who the viewer is, the inbox, and the drafts. It is not
// the voice client's, and nothing here reads or writes it: opening, switching
// or closing a conversation changes the middle of the page and never the
// voice destination (the voice strip is mounted beside it, untouched).
import { createContext, useContext, useEffect, useMemo, useSyncExternalStore, type ReactNode } from 'react';
import { publishUnread } from '../state/unread';
import { createDmSession, type DmAccessRefusal, type DmApi } from './api';
import { pendingSends, type PendingSends } from './model';
import { useDmInbox, type Inbox } from './useDmInbox';

export interface DmDrafts {
  get(conversation: number): string;
  set(conversation: number, text: string): void;
}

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

export function useDmValue(allowed: boolean, scope: string, me: number, source?: DmApi) {
  const session = useMemo(() => allowed && source === undefined ? createDmSession() : null, [allowed, source, scope]);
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
  // Drafts are per conversation (kind and id, never an id alone) and live as
  // long as the scope: an account or server change drops them.
  const drafts = useMemo<DmDrafts>(() => {
    const held = new Map<string, string>();
    return {
      get: (conversation) => held.get(`dm:${String(conversation)}`) ?? '',
      set: (conversation, text) => {
        if (text === '') held.delete(`dm:${String(conversation)}`);
        else held.set(`dm:${String(conversation)}`, text);
      },
    };
  }, [scope]);
  const sendsFor = useMemo(() => {
    const held = new Map<number, PendingSends>();
    return (conversation: number) => {
      const existing = held.get(conversation);
      if (existing !== undefined) return existing;
      const sends = pendingSends();
      held.set(conversation, sends);
      return sends;
    };
  }, [scope]);
  const dm: DmValue | null = api === null ? null : { api, scope, me, inbox, drafts, sendsFor };
  const dmAccess: DmValue | DmUnavailable = dm ?? refusal ?? 'capability_missing';
  return { dm, dmAccess, selectDm: inbox.select };
}
