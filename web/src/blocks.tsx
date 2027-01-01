// Personal blocks (issue #1832, docs/design/blocks.md). The signed-in person's
// block list, read from the server (GET /v1/blocks) and read again when the
// server says it changed (conch.blocks_changed.v1, on the events socket of the
// open channel and, since #3710, on the person stream) or a socket reconnects,
// so a block made on one device reaches the others without a reload. The signal
// says no more than that: who is blocked comes only from this list.
//
// A block is a preference, not a security boundary. It collapses the blocked
// person's messages in this person's log, search and threads, keeps them out
// of this person's alerts, and mutes them locally in voice
// (voice/volumes.ts). It hides nothing from anyone else and is never shown to
// the person blocked. Approval and admin-action cards are decisions and are
// never collapsed or silenced (isBlockExempt); moderation notices and
// tombstones never come from the author and are never collapsed either.
import { createContext, useCallback, useContext, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { blockPrincipal, guardSignIn, listBlocks, unblockPrincipal } from './api';
import { backoff } from './state/feed';
import { dismissOnEscape, useRemovedFocus } from './pageModal';
import { personHub, type PersonHub } from './state/personHub';
import { adminActionV1PayloadSchema, approvalV1PayloadSchema, type BlockV1, type MessageV2 } from './schema/generated';
import { busyButton } from './busyButton';

// How long after the first of a burst of signals the list is read.
export const blocksCoalesce = 250;
const firstReadWait = 500;
const alertWait = 2_000;
const readTimeout = 10_000;

// isBlockExempt is the server's schema.BlockExemptPayload: a message carrying
// a decision is shown and alerted whatever the reader blocks. A removed
// message (a tombstone, by a moderator or the author) is also never collapsed:
// it holds nothing of the author's to hide, and a moderation notice must show.
export function isBlockExempt(message: Pick<MessageV2, 'payload' | 'removed'>): boolean {
  if (message.removed === true) return true;
  const schema = message.payload?.schema;
  return schema === approvalV1PayloadSchema || schema === adminActionV1PayloadSchema;
}

// isCollapsedFor says whether message is collapsed for a reader who blocks
// the ids in blocked: its author is blocked and it is not exempt.
export function isCollapsedFor(blocked: ReadonlySet<number>, message: Pick<MessageV2, 'author_id' | 'payload' | 'removed'>): boolean {
  return blocked.has(message.author_id) && !isBlockExempt(message);
}

export interface Blocks {
  // The ids blocked, for the checks above.
  readonly blocked: ReadonlySet<number>;
  // The list as the server holds it, oldest first, for Settings.
  readonly list: readonly BlockV1[];
  // Whether the list has been read since sign-in.
  readonly loaded: boolean;
  readonly block: (id: number) => Promise<boolean>;
  readonly unblock: (id: number) => Promise<boolean>;
  // signal is a socket's word that the list may have changed.
  readonly signal: () => void;
}

const none: Blocks = {
  blocked: new Set(),
  list: [],
  loaded: false,
  block: () => Promise.resolve(false),
  unblock: () => Promise.resolve(false),
  signal: () => undefined,
};

const BlocksContext = createContext<Blocks>(none);

export function useBlocksContext(): Blocks {
  return useContext(BlocksContext);
}

export function BlocksProvider({ value, children }: { readonly value: Blocks; readonly children: ReactNode }) {
  return <BlocksContext.Provider value={value}>{children}</BlocksContext.Provider>;
}

type BlockCommands = Pick<Blocks, 'signal' | 'block' | 'unblock'>;
const emptyList: readonly BlockV1[] = [];

// useBlocks holds the list for a signed-in person. A guest keeps no list.
export function useBlocks(account: string | null, {
  hub = personHub,
  expectsStream = true,
}: { readonly hub?: PersonHub; readonly expectsStream?: boolean } = {}): Blocks & { readonly waitingForBlocks: boolean } {
  const scope = useMemo(() => ({ commands: null as BlockCommands | null }), [account, hub]);
  const streamExpected = useRef(expectsStream);
  streamExpected.current = expectsStream;
  const initial = { scope, list: emptyList, loaded: false, waitingForBlocks: account !== null };
  const [saved, setSaved] = useState(initial);
  const { list, loaded, waitingForBlocks } = saved.scope === scope ? saved : initial;

  useLayoutEffect(() => {
    if (account === null) return;
    setSaved({ scope, list: emptyList, loaded: false, waitingForBlocks: true });
    const sameSignIn = guardSignIn();
    let active = true;
    const current = () => active && sameSignIn();
    let timer: number | undefined;
    let timeout: number | undefined;
    let request: { readonly controller: AbortController; stale: boolean } | undefined;
    let failures = 0;
    let stopped = false;
    let started = false;
    let opened = false;
    let writes = 0;
    const stopWaiting = () => {
      window.clearTimeout(holdAlerts);
      if (current()) setSaved((now) => ({ ...now, waitingForBlocks: false }));
    };
    const holdAlerts = window.setTimeout(stopWaiting, alertWait);

    function schedule(delay: number) {
      if (!current() || stopped || timer !== undefined) return;
      timer = window.setTimeout(() => {
        timer = undefined;
        void read();
      }, delay);
    }

    async function read() {
      if (!current() || stopped || request !== undefined) return;
      started = true;
      const before = writes;
      const controller = new AbortController();
      const pending = { controller, stale: false };
      request = pending;
      timeout = window.setTimeout(() => { controller.abort(); }, readTimeout);
      const result = await listBlocks(controller.signal);
      window.clearTimeout(timeout);
      request = undefined;
      if (!current()) return;
      if (!result.ok) {
        const { status } = result;
        if (result.failure === 'network' || status === 408 || status === 429 || (status ?? 0) >= 500) {
          const tries = failures++;
          const delay = result.retryAfter === undefined ? backoff(tries) : result.retryAfter * 1000;
          schedule(Math.min(delay, 2 ** 31 - 1));
        } else {
          stopped = true;
          stopWaiting();
        }
        return;
      }
      failures = 0;
      // A write or a signal while this read was out may be newer than its
      // snapshot. Keep the current list and ask again.
      if (!pending.stale && before === writes) {
        window.clearTimeout(holdAlerts);
        setSaved({ scope, list: result.value.blocks, loaded: true, waitingForBlocks: false });
      } else schedule(blocksCoalesce);
    }

    const signal = () => {
      if (request !== undefined) request.stale = true;
      else schedule(blocksCoalesce);
    };
    scope.commands = {
      signal,
      block: async (id) => {
        if (!current()) return false;
        const result = await blockPrincipal(id);
        if (!current() || !result.ok) return false;
        writes++;
        const entry = result.value;
        setSaved((now) => now.list.some((b) => b.principal_id === id) ? now : { ...now, list: [...now.list, entry] });
        return true;
      },
      unblock: async (id) => {
        if (!current()) return false;
        const result = await unblockPrincipal(id);
        if (!current() || !result.ok) return false;
        writes++;
        setSaved((now) => ({ ...now, list: now.list.filter((b) => b.principal_id !== id) }));
        return true;
      },
    };

    // Give a person stream time to open if this sign-in can use one. The
    // stream cannot replay changes made while it was closed.
    if (streamExpected.current) schedule(firstReadWait);
    else void read();
    const unsubscribe = hub.subscribe({
      scope: account,
      passive: true,
      receive: (event) => {
        if ('open' in event) {
          if (!started) {
            window.clearTimeout(timer);
            timer = undefined;
            void read();
          } else if (opened || request === undefined) {
            // A reconnect may span another change, even with a read out.
            signal();
          }
          opened = true;
        } else if ('frame' in event && event.frame.kind === 'blocks_changed') signal();
      },
    });
    return () => {
      active = false;
      scope.commands = null;
      unsubscribe();
      window.clearTimeout(timer);
      window.clearTimeout(timeout);
      window.clearTimeout(holdAlerts);
      request?.controller.abort();
    };
  }, [account, hub, scope]);

  const signal = useCallback(() => { scope.commands?.signal(); }, [scope]);
  const block = useCallback((id: number) => scope.commands?.block(id) ?? none.block(id), [scope]);
  const unblock = useCallback((id: number) => scope.commands?.unblock(id) ?? none.unblock(id), [scope]);
  const blocked = useMemo(() => new Set(list.map((b) => b.principal_id)), [list]);
  return useMemo(() => ({ blocked, list, loaded, waitingForBlocks, block, unblock, signal }),
    [blocked, list, loaded, waitingForBlocks, block, unblock, signal]);
}

// The words every confirmation uses: what blocking does and does not do.
export const blockExplanation =
  'Their messages collapse to “Blocked message” for you, they no longer alert you, and they are muted for you in voice. ' +
  'Blocking does not remove them from anything or stop them reading what you write in a channel you share, and they are not told.';

// BlockedRow is a collapsed message: one row, with Show, which reveals it for
// this view only (nothing is stored).
export function BlockedRow({ onShow }: { readonly onShow: () => void }) {
  return (
    <div className="blocked-message" role="note">
      <span className="blocked-message-label">Blocked message</span>
      <button type="button" className="link-button blocked-message-show" onClick={onShow}>
        Show
      </button>
    </div>
  );
}

// BlockConfirm asks before a block, saying what it does and does not do, with
// focus on Cancel. Escape and Cancel close it; so does a block that is made.
export function BlockConfirm({ id, name, onClose }: { readonly id: number; readonly name: string; readonly onClose: () => void }) {
  const { block } = useBlocksContext();
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);
  const cancel = useRef<HTMLButtonElement>(null);
  const questionId = useId();
  useEffect(() => {
    cancel.current?.focus();
  }, []);
  return (
    <div role="group" aria-labelledby={questionId} className="member-confirm block-confirm" onKeyDown={(event) => { dismissOnEscape(event, onClose); }}>
      <p id={questionId}>{`Block ${name}? ${blockExplanation}`}</p>
      {failed ? <p role="alert">{`Could not block ${name}. Try again.`}</p> : null}
      <div className="actions">
        <button
          type="button"
          {...busyButton(busy)}
          onClick={() => {
            if (busy) return;
            setBusy(true);
            setFailed(false);
            void block(id).then((ok) => {
              setBusy(false);
              if (ok) onClose();
              else setFailed(true);
            });
          }}
        >
          Yes, block
        </button>
        <button ref={cancel} type="button" onClick={onClose}>
          Cancel
        </button>
      </div>
    </div>
  );
}

const unblockFailure = (name: string) => `Could not unblock ${name}. Try again.`;

function ProfileUnblock({ id, name }: { readonly id: number; readonly name: string }) {
  const { unblock } = useBlocksContext();
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);
  const pending = useRef(false);

  function remove() {
    if (pending.current) return;
    pending.current = true;
    setBusy(true);
    setFailed(false);
    void unblock(id).then((ok) => {
      pending.current = false;
      setBusy(false);
      setFailed(!ok);
    });
  }

  return (
    <>
      <button type="button" className="profile-card-block" {...busyButton(busy)} onClick={remove}>
        Unblock
      </button>
      {failed ? <p role="alert">{unblockFailure(name)}</p> : null}
    </>
  );
}

// BlockToggle is the profile card's control: Block… (which asks first) or
// Unblock. It shows nothing on the viewer's own card, or before the list is
// read (a guest's page never reads one).
export function BlockToggle({ id, name, viewer }: { readonly id: number; readonly name: string; readonly viewer?: number }) {
  const { blocked, loaded } = useBlocksContext();
  const [asking, setAsking] = useState(false);
  const control = useRef<HTMLDivElement>(null);
  const restore = useRemovedFocus(() => control.current?.querySelector<HTMLElement>('.profile-card-block')?.focus());
  if (!loaded || id === viewer) return null;
  return (
    <div ref={control} className="profile-block-controls" {...restore}>
      {blocked.has(id) ? <ProfileUnblock key={id} id={id} name={name} />
        : asking ? <BlockConfirm id={id} name={name} onClose={() => { setAsking(false); }} />
        : <button type="button" className="profile-card-block" onClick={() => { setAsking(true); }}>Block…</button>}
    </div>
  );
}

// BlockedPeople is Settings' list of the people this person blocks, oldest
// first, each with Unblock. It is read from the server, so every device shows
// the same list.
export function BlockedPeople() {
  const { list, loaded, unblock } = useBlocksContext();
  const [failed, setFailed] = useState<string | null>(null);
  if (!loaded) return null;
  return (
    <div className="blocked-people">
      <h3>Blocked people</h3>
      <p className="hint">{blockExplanation}</p>
      {list.length === 0 ? (
        <p>You have not blocked anyone.</p>
      ) : (
        <ul>
          {list.map((b) => (
            <li key={b.principal_id}>
              <span>{b.kind === 'agent' ? `${b.name} (agent)` : b.name}</span>{' '}
              <button
                type="button"
                onClick={() => {
                  setFailed(null);
                  void unblock(b.principal_id).then((ok) => {
                    if (!ok) setFailed(unblockFailure(b.name));
                  });
                }}
              >
                Unblock
              </button>
            </li>
          ))}
        </ul>
      )}
      {failed === null ? null : <p role="alert">{failed}</p>}
    </div>
  );
}
