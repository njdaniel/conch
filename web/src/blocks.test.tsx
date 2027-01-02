// Personal blocks in the page (issue #1832): the collapsed row and its Show,
// the decision-card and tombstone exceptions, the frame, the alert rule and
// the voice default. No network, no browser, no conchd.
import { act, cleanup, fireEvent, render, renderHook, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { parseEventFrame } from './agents/frames';
import { blockPrincipal, listBlocks, unblockPrincipal } from './api';
import { blocksCoalesce, BlockConfirm, BlocksProvider, BlockToggle, isBlockExempt, isCollapsedFor, useBlocks, type Blocks } from './blocks';
import { Message } from './Conversation';
import type { BlockV1 } from './schema/generated';
import type { MessageV2 } from './schema/message';
import { parsePersonFrame } from './state/personStream';
import type { PersonEvent, PersonHub, PersonSubscriber } from './state/personHub';
import { held, pressTwice } from './pressTwice.testing';
import { later } from './dm/testkit';

const { guardSignIn } = vi.hoisted(() => ({ guardSignIn: vi.fn((): (() => boolean) => () => true) }));
vi.mock('./api', async (original) => ({
  ...(await original<typeof import('./api')>()), guardSignIn, listBlocks: vi.fn(), blockPrincipal: vi.fn(), unblockPrincipal: vi.fn(),
}));

afterEach(cleanup);

const at = '2026-11-19T12:00:00.000Z';
const blocker = 1;
const blockedId = 9;

function message(over: Partial<MessageV2> = {}): MessageV2 {
  return { schema: 'conch.message.v2', id: 50, channel_id: 7, author_id: blockedId, body: 'something unkind', created_at: at, ...over };
}

function blocksOf(ids: readonly number[], over: Partial<Blocks> = {}): Blocks {
  return {
    blocked: new Set(ids),
    list: ids.map((id) => ({ principal_id: id, name: `p${String(id)}`, kind: 'human' as const, created_at: at })),
    loaded: true,
    block: vi.fn(() => Promise.resolve(true)),
    unblock: vi.fn(() => Promise.resolve(true)),
    signal: vi.fn(),
    ...over,
  };
}

function renderMessage(m: MessageV2, blocks: Blocks) {
  return render(
    <BlocksProvider value={blocks}>
      <ul>
        <Message message={m} people={new Map([[blockedId, { kind: 'human', name: 'marlow' }]])} nets={new Map()} viewer={blocker} channel="general" sent={false} cont={false} />
      </ul>
    </BlocksProvider>,
  );
}

describe('the collapsed row', () => {
  it('a blocked person’s message is one row, Blocked message, and Show reveals it', () => {
    renderMessage(message(), blocksOf([blockedId]));
    expect(screen.getByText('Blocked message')).toBeTruthy();
    expect(screen.queryByText('something unkind')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Show' }));
    expect(screen.getByText('something unkind')).toBeTruthy();
    expect(screen.queryByText('Blocked message')).toBeNull();
  });

  it('Show is for this view only: another rendering collapses it again', () => {
    const first = renderMessage(message(), blocksOf([blockedId]));
    fireEvent.click(screen.getByRole('button', { name: 'Show' }));
    first.unmount();
    renderMessage(message(), blocksOf([blockedId]));
    expect(screen.getByText('Blocked message')).toBeTruthy();
  });

  it('nobody blocked: the message shows as it is', () => {
    renderMessage(message(), blocksOf([]));
    expect(screen.getByText('something unkind')).toBeTruthy();
    expect(screen.queryByText('Blocked message')).toBeNull();
  });

  it.each([
    ['an approval card', { payload: { schema: 'conch.approval.v1', data: {} } }],
    ['an admin-action card', { payload: { schema: 'conch.admin_action.v1', data: {} } }],
    ['a tombstone', { removed: true, body: '' }],
  ])('%s from a blocked person is never collapsed', (_name, over) => {
    const m = message(over);
    expect(isBlockExempt(m)).toBe(true);
    expect(isCollapsedFor(new Set([blockedId]), m)).toBe(false);
  });

  it('another payload follows the block', () => {
    expect(isCollapsedFor(new Set([blockedId]), message({ payload: { schema: 'conch.chart.v1', data: {} } }))).toBe(true);
  });
});

it('returns to Block… when Escape dismisses the question', () => {
  const outer = vi.fn();
  render(<div onKeyDown={outer}><BlocksProvider value={blocksOf([])}><BlockToggle id={blockedId} name="marlow" viewer={blocker} /></BlocksProvider></div>);
  fireEvent.click(screen.getByRole('button', { name: 'Block…' }));
  const cancel = screen.getByRole('button', { name: 'Cancel' });
  expect(document.activeElement).toBe(cancel);
  fireEvent.keyDown(cancel, { key: 'Escape' });
  expect(outer).not.toHaveBeenCalled();
  expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Block…' }));
});

describe('the controls', () => {
  it('Block… asks first, saying what it does and does not do', async () => {
    const blocks = blocksOf([]);
    render(<BlocksProvider value={blocks}><BlockToggle id={blockedId} name="marlow" viewer={blocker} /></BlocksProvider>);
    fireEvent.click(screen.getByRole('button', { name: 'Block…' }));
    const question = screen.getByRole('group');
    expect(question.textContent).toContain('Block marlow?');
    expect(question.textContent).toContain('does not remove them from anything');
    expect(question.textContent).toContain('they are not told');
    expect(document.activeElement?.textContent).toBe('Cancel');
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Yes, block' }));
      await Promise.resolve();
    });
    expect(blocks.block).toHaveBeenCalledWith(blockedId);
  });

  it('Cancel and Escape send nothing', () => {
    const blocks = blocksOf([]);
    const onClose = vi.fn();
    render(<BlocksProvider value={blocks}><BlockConfirm id={blockedId} name="marlow" onClose={onClose} /></BlocksProvider>);
    fireEvent.keyDown(screen.getByRole('group'), { key: 'Escape' });
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(onClose).toHaveBeenCalledTimes(2);
    expect(blocks.block).not.toHaveBeenCalled();
  });

  it('reports a refused unblock in the card, ignores a second press and lets the button retry', async () => {
    const answer = later<boolean>();
    const unblock = vi.fn<(id: number) => Promise<boolean>>().mockResolvedValue(true).mockReturnValueOnce(answer.promise);
    const card = (ids: readonly number[]) => (
      <BlocksProvider value={blocksOf(ids, { unblock })}><BlockToggle id={blockedId} name="marlow" viewer={blocker} /></BlocksProvider>
    );
    const view = render(card([blockedId]));
    const button = screen.getByRole('button', { name: 'Unblock' });
    fireEvent.click(button);
    fireEvent.click(button);
    await act(async () => { answer.resolve(false); await answer.promise; });
    expect(screen.getByRole('alert').textContent).toBe('Could not unblock marlow. Try again.');
    expect(unblock).toHaveBeenCalledTimes(1);

    const retry = later<boolean>();
    unblock.mockReturnValueOnce(retry.promise);
    fireEvent.click(button);
    expect(unblock).toHaveBeenCalledTimes(2);
    view.rerender(<BlocksProvider value={blocksOf([blockedId], { unblock })}>{null}</BlocksProvider>);
    view.rerender(card([blockedId]));
    await act(async () => { retry.resolve(false); await retry.promise; });
    expect(screen.queryByRole('alert')).toBeNull();
    expect(screen.getByRole('button', { name: 'Unblock' }).hasAttribute('aria-disabled')).toBe(false);
  });

  it('a blocked person’s card offers Unblock; one’s own card and a guest’s page offer nothing', () => {
    const blocks = blocksOf([blockedId]);
    const { rerender } = render(<BlocksProvider value={blocks}><BlockToggle id={blockedId} name="marlow" viewer={blocker} /></BlocksProvider>);
    fireEvent.click(screen.getByRole('button', { name: 'Unblock' }));
    expect(blocks.unblock).toHaveBeenCalledWith(blockedId);
    rerender(<BlocksProvider value={blocks}><BlockToggle id={blocker} name="me" viewer={blocker} /></BlocksProvider>);
    expect(screen.queryByRole('button')).toBeNull();
    rerender(<BlocksProvider value={blocksOf([], { loaded: false })}><BlockToggle id={blockedId} name="marlow" viewer={blocker} /></BlocksProvider>);
    expect(screen.queryByRole('button')).toBeNull();
  });
});

describe('the blocks_changed frame', () => {
  it('is read as a signal with no content', () => {
    expect(parseEventFrame(JSON.stringify({ schema: 'conch.blocks_changed.v1' }))).toEqual({ kind: 'blocksChanged' });
    expect(parseEventFrame(JSON.stringify({ schema: 'conch.blocks_changed.v1', extra: 1 }))).toEqual({ kind: 'blocksChanged' });
    expect(parseEventFrame(JSON.stringify({ schema: 'conch.blocks_changed.v2' }))).toBeNull();
  });
});

describe('when the list is read', () => {
  const entry: BlockV1 = { principal_id: blockedId, name: 'marlow', kind: 'human', created_at: at };
  let server: BlockV1[] = [];
  const reads = vi.mocked(listBlocks);
  const said = parsePersonFrame('{"schema":"conch.blocks_changed.v1"}');

  beforeEach(() => {
    vi.useFakeTimers();
    server = [];
    reads.mockReset();
    guardSignIn.mockReset();
    reads.mockImplementation(() => Promise.resolve({ ok: true, value: { blocks: server, limit: 1000 } }));
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  // signedIn is useBlocks after its first read, with a person stream the test
  // speaks for. The events socket's word is signal, as App.tsx passes it.
  async function signedIn(enabled = true, start = 500) {
    const subscribers = new Set<PersonSubscriber>();
    const hub: PersonHub = {
      subscribe: (subscriber) => {
        subscribers.add(subscriber);
        return () => { subscribers.delete(subscriber); };
      },
    };
    const hook = renderHook((props: { account: string | null }) => useBlocks(props.account, { hub }), { initialProps: { account: enabled ? 'me' : null } });
    const wait = async (ms: number) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };
    await wait(start);
    const stream = (event: { open: true } | { frame: NonNullable<ReturnType<typeof parsePersonFrame>> }) => {
      const told: PersonEvent = { connection: 1, ...event };
      act(() => { for (const s of subscribers) s.receive(told); });
    };
    return { hook, subscribers, stream, wait };
  }

  it.each([
    ['the person stream', ['stream']],
    ['the events socket, all an older server has', ['events']],
    ['both sockets', ['events', 'stream']],
    ['both sockets, the other way round', ['stream', 'events']],
    ['a burst on both', ['stream', 'events', 'stream', 'events']],
  ])('a change told by %s is one read', async (_name, tellers) => {
    const { hook, stream, wait } = await signedIn();
    expect(reads).toHaveBeenCalledTimes(1);
    server = [entry];
    for (const teller of tellers) {
      if (teller === 'events') act(() => { hook.result.current.signal(); });
      else if (said !== null) stream({ frame: said });
      await wait(20);
    }
    // In small steps: in one, React would draw two reads as one.
    for (let ms = 0; ms < 2 * blocksCoalesce; ms += 10) await wait(10);
    expect(reads).toHaveBeenCalledTimes(2);
    expect([...hook.result.current.blocked]).toEqual([blockedId]);
  });

  it('each time the person stream opens, since a change while it was not is not sent again', async () => {
    const { hook, stream, wait } = await signedIn();
    server = [entry];
    stream({ open: true });
    await wait(blocksCoalesce);
    expect(reads).toHaveBeenCalledTimes(2);
    expect([...hook.result.current.blocked]).toEqual([blockedId]);
  });

  it('other frames read nothing', async () => {
    const { stream, wait } = await signedIn();
    stream({ frame: { kind: 'dm_changed', changed: { schema: 'conch.dm_changed.v1', kind: 'read', conversation_id: 1 } } });
    await wait(10 * blocksCoalesce);
    expect(reads).toHaveBeenCalledTimes(1);
  });

  it('it listens only to a connection others hold, and only while signed in', async () => {
    const { hook, subscribers } = await signedIn();
    expect([...subscribers].map((s) => s.passive)).toEqual([true]);
    hook.rerender({ account: null });
    expect(subscribers.size).toBe(0);
    const guest = await signedIn(false);
    expect(guest.subscribers.size).toBe(0);
  });

  it('honors Retry-After and coalesces both sockets into a retry already due', async () => {
    reads.mockResolvedValueOnce({ ok: false, failure: 'invalid', status: 429, retryAfter: 2 });
    const { hook, stream, wait } = await signedIn();
    act(() => { hook.result.current.signal(); });
    if (said !== null) stream({ frame: said });
    stream({ open: true });
    await wait(1999);
    expect(reads).toHaveBeenCalledTimes(1);
    server = [entry];
    await wait(1);
    expect(reads).toHaveBeenCalledTimes(2);
    expect(hook.result.current.list).toEqual([entry]);
  });

  it('backs off and caps the wait, keeping the last good list', async () => {
    const random = vi.spyOn(Math, 'random').mockReturnValue(1);
    try {
      server = [entry];
      const { hook, wait } = await signedIn();
      reads.mockResolvedValue({ ok: false, failure: 'network' });
      act(() => { hook.result.current.signal(); });
      await wait(blocksCoalesce);
      for (const [index, delay] of [1000, 2000, 4000, 8000, 16000, 30000, 30000].entries()) {
        await wait(delay - 1);
        expect(reads).toHaveBeenCalledTimes(index + 2);
        expect(hook.result.current.list).toEqual([entry]);
        await wait(1);
        expect(reads).toHaveBeenCalledTimes(index + 3);
      }
    } finally {
      random.mockRestore();
    }
  });

  it.each([
    { ok: false, failure: 'unauthorized' },
    { ok: false, failure: 'invalid', status: 403 },
  ] as const)('stops asking after a final refusal (%o)', async (refusal) => {
    reads.mockResolvedValueOnce(refusal);
    const { hook, stream, wait } = await signedIn();
    stream({ open: true });
    act(() => { hook.result.current.signal(); });
    await wait(60_000);
    expect(reads).toHaveBeenCalledTimes(1);
    expect(hook.result.current.loaded).toBe(false);
  });

  it('reads once when the stream opens just after sign-in and sees changes made before it opened', async () => {
    const { hook, stream, wait } = await signedIn(true, 100);
    expect(reads).not.toHaveBeenCalled();
    server = [entry];
    stream({ open: true });
    await wait(500);
    expect(reads).toHaveBeenCalledTimes(1);
    expect(hook.result.current.list).toEqual([entry]);
  });

  it('does not queue a second read when the first stream opens during the first read', async () => {
    const first = later<Awaited<ReturnType<typeof listBlocks>>>();
    reads.mockReturnValueOnce(first.promise);
    const { stream, wait } = await signedIn();
    stream({ open: true });
    await wait(500);
    expect(reads).toHaveBeenCalledTimes(1);
    first.resolve({ ok: true, value: { blocks: [entry], limit: 1000 } });
    await wait(500);
    expect(reads).toHaveBeenCalledTimes(1);
  });

  it('queues one fresh read when both sockets report a change during a read', async () => {
    const first = later<Awaited<ReturnType<typeof listBlocks>>>();
    reads.mockReturnValueOnce(first.promise);
    const { hook, stream, wait } = await signedIn();
    act(() => { hook.result.current.signal(); });
    if (said !== null) stream({ frame: said });
    await wait(blocksCoalesce);
    expect(reads).toHaveBeenCalledTimes(1);
    server = [entry];
    first.resolve({ ok: true, value: { blocks: [], limit: 1000 } });
    await wait(0);
    expect(hook.result.current.loaded).toBe(false);
    await wait(blocksCoalesce);
    expect(reads).toHaveBeenCalledTimes(2);
    expect(hook.result.current.list).toEqual([entry]);
  });

  it.each(['block', 'unblock'] as const)('an older answer cannot undo a successful %s', async (change) => {
    const oldList = change === 'block' ? [] : [entry];
    const newList = change === 'block' ? [entry] : [];
    server = oldList;
    const { hook, wait } = await signedIn();
    const stale = later<Awaited<ReturnType<typeof listBlocks>>>();
    reads.mockReturnValueOnce(stale.promise);
    vi.mocked(blockPrincipal).mockResolvedValueOnce({ ok: true, value: entry });
    vi.mocked(unblockPrincipal).mockResolvedValueOnce({ ok: true, value: null });
    act(() => { hook.result.current.signal(); });
    await wait(blocksCoalesce);
    await act(async () => { expect(await hook.result.current[change](blockedId)).toBe(true); });
    server = newList;
    stale.resolve({ ok: true, value: { blocks: oldList, limit: 1000 } });
    await wait(0);
    expect(hook.result.current.list).toEqual(newList);
    await wait(blocksCoalesce);
    expect(reads).toHaveBeenCalledTimes(3);
  });

  it('cancels the pending retry on sign-out and drops a read already out', async () => {
    reads.mockResolvedValueOnce({ ok: false, failure: 'network' });
    const { hook, wait } = await signedIn();
    hook.rerender({ account: null });
    await wait(60_000);
    expect(reads).toHaveBeenCalledTimes(1);
    expect(hook.result.current.list).toEqual([]);

    const old = later<Awaited<ReturnType<typeof listBlocks>>>();
    reads.mockReturnValueOnce(old.promise);
    hook.rerender({ account: 'me' });
    await wait(500);
    expect(reads).toHaveBeenCalledTimes(2);
    hook.rerender({ account: null });
    old.resolve({ ok: true, value: { blocks: [entry], limit: 1000 } });
    await wait(0);
    expect(hook.result.current.list).toEqual([]);
  });

  it('a retry cannot run after another tab replaces the sign-in, even before a rerender', async () => {
    let active = true;
    guardSignIn.mockReturnValue(() => active);
    reads.mockResolvedValueOnce({ ok: false, failure: 'network' });
    const { hook, wait } = await signedIn();
    active = false;
    act(() => { hook.result.current.signal(); });
    await wait(60_000);
    expect(reads).toHaveBeenCalledTimes(1);
  });

  it('an older account’s delayed answer cannot land on a new account', async () => {
    server = [entry];
    const { hook, wait } = await signedIn();
    const old = later<Awaited<ReturnType<typeof listBlocks>>>();
    reads.mockReturnValueOnce(old.promise);
    act(() => { hook.result.current.signal(); });
    await wait(blocksCoalesce);
    hook.rerender({ account: 'someone else' });
    expect(hook.result.current.list).toEqual([]);
    server = [];
    await wait(500);
    expect(reads).toHaveBeenCalledTimes(3);
    expect(hook.result.current.loaded).toBe(true);
    old.resolve({ ok: true, value: { blocks: [entry], limit: 1000 } });
    await wait(0);
    expect(hook.result.current.list).toEqual([]);
  });

  it('gives alerts a short wait for the first list even when the read hangs', async () => {
    reads.mockImplementationOnce((signal) => new Promise((resolve) => {
      signal?.addEventListener('abort', () => { resolve({ ok: false, failure: 'network' }); }, { once: true });
    }));
    const { hook, wait } = await signedIn();
    expect(hook.result.current.waitingForBlocks).toBe(true);
    await wait(1500);
    expect(hook.result.current.waitingForBlocks).toBe(false);
    expect(hook.result.current.loaded).toBe(false);
    await wait(9_500);
    expect(reads).toHaveBeenCalledTimes(2);
    expect(hook.result.current.loaded).toBe(true);
  });
});

describe('while the block is sent (#3777)', () => {
  it('keeps Yes, block focusable and sends one request for two presses', () => {
    const blocks = blocksOf([], { block: vi.fn(() => held<boolean>()) });
    render(<BlocksProvider value={blocks}><BlockToggle id={blockedId} name="marlow" viewer={blocker} /></BlocksProvider>);
    fireEvent.click(screen.getByRole('button', { name: 'Block…' }));
    pressTwice(screen.getByRole('button', { name: 'Yes, block' }));
    expect(blocks.block).toHaveBeenCalledTimes(1);
  });
});
