import { useLayoutEffect, useMemo, useRef } from 'react';
import { loadDmStored } from '../state/draftStore';
import type { DmApi } from './api';
import { dmDrafts, type DmDraftMemory, type DmDrafts } from './drafts';
import { pendingFromStored, pendingSends, type Pending, type PendingSends } from './model';

interface KeptDmDrafts {
  readonly principal: number;
  readonly scope: string;
  readonly drafts: ReturnType<DmDrafts['snapshot']>;
  readonly pending: ReadonlyMap<number, readonly Pending[]>;
}

export interface DmDraftHandoff {
  readonly kept: { readonly current: { dms: KeptDmDrafts | null } };
  readonly keepEnded: boolean | undefined;
}

function dmOwners(api: DmApi | null, memory: DmDraftMemory | undefined, scope: string, principal: number) {
  const drafts = dmDrafts(api, memory);
  const sends = new Map<number, PendingSends>();
  function sendsFor(conversation: number) {
    const existing = sends.get(conversation);
    if (existing !== undefined) return existing;
    const owner = pendingSends(memory === undefined ? undefined : { ...memory, conversation });
    sends.set(conversation, owner);
    return owner;
  }
  const cancelWaiting = (blocked?: ReadonlySet<number>) => {
    for (const owner of sends.values()) owner.cancelWaiting(blocked);
  };

  return {
    principal,
    drafts,
    sendsFor,
    cancelWaiting,
    snapshot: (): KeptDmDrafts => {
      const pending = new Map<number, readonly Pending[]>();
      const stored = memory === undefined ? undefined : loadDmStored(memory.principal, memory.scope);
      for (const [id, entries] of Object.entries(stored?.pending ?? {})) pending.set(Number(id), pendingFromStored(entries));
      for (const [id, owner] of sends) {
        const entries = owner.get();
        if (entries.length > 0) pending.set(id, entries.map((send) => ({
          ...send, status: send.status === 'sending' ? 'unconfirmed' : send.status, restored: true,
        })));
        else pending.delete(id);
      }
      return { principal, scope, drafts: drafts.snapshot(), pending };
    },
    restore: (kept: KeptDmDrafts) => {
      drafts.restore(kept.drafts);
      for (const [id, pending] of kept.pending) {
        sendsFor(id).update((current) => [...pending.filter((send) => !current.some((line) => line.nonce === send.nonce)), ...current]);
      }
    },
    start: () => {
      drafts.start();
      for (const owner of sends.values()) owner.start();
    },
    stop: () => {
      for (const owner of sends.values()) owner.stop();
      drafts.stop();
    },
  };
}

export function useDmDraftOwners(api: DmApi | null, memory: DmDraftMemory | undefined, scope: string, me: number, lost: boolean, handoff?: DmDraftHandoff) {
  const owners = useMemo(() => dmOwners(api, memory, scope, me), [api, memory, scope, me]);
  const current = useRef<typeof owners | null>(null);
  const { kept, keepEnded } = handoff ?? {};
  useLayoutEffect(() => () => {
    current.current?.stop();
    current.current = null;
  }, []);
  useLayoutEffect(() => {
    const previous = current.current;
    if (previous !== owners) {
      // Capture before stopping the owners and before the page clears the tab store.
      if (kept !== undefined && previous !== null && previous.principal > 0 && keepEnded !== undefined) {
        previous.cancelWaiting();
        if (keepEnded) kept.current.dms ??= previous.snapshot();
        else kept.current.dms = null;
      }
      previous?.stop();
      owners.start();
      current.current = owners;
    }
    const saved = kept?.current.dms;
    if (kept === undefined || saved == null || me === 0) return;
    const same = saved.principal === me && saved.scope === scope;
    if (same && !lost && api === null) return;
    kept.current.dms = null;
    if (same && !lost) owners.restore(saved);
  }, [owners, kept, keepEnded, me, scope, api, lost]);
  return owners;
}
