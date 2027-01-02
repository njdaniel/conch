import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import * as credentials from '../api';
import { listChannels, restore } from '../api';
import { BlocksProvider, type Blocks } from '../blocks';
import { PrivateCallProvider } from '../calls/PrivateCallControls';
import type { PrivateCallAPI } from '../calls/api';
import { DmInbox } from './DmInbox';
import { editPausedText, editWaitsText } from '../EditConflict';
import type { DMConversationV1, DMMessageV1, DMReadStateV1, ListDMMessagesResponseV1 } from '../schema/generated';
import { dmApi, type DmApi } from './api';
import { DmMissedCalls, DmProvider } from './DmContext';
import { DmRoute } from './DmRoute';
import { DmTranscript } from './DmTranscript';
import { removedBody } from './model';
import { conversation, fake, fixture, later, me, mockOperationAvailability, ownMessage, peerMessage, removedMessage, snapshot, snapshotNaming, type Fake } from './testkit';

const scope = 'https://a.example|3';
const readerZone = process.env.TZ;

function mount(f: Fake, id = 12, draft = '', where = scope) {
  const typed: string[] = [];
  const view = (conversationId: number, s: string) => (
    <DmTranscript conversationId={conversationId} api={f.api} scope={s} viewer={me} draft={draft} onDraft={(_c, text) => { typed.push(text); }} />
  );
  const result = render(view(id, where));
  return { ...result, typed, show: (conversationId: number, s = where) => { result.rerender(view(conversationId, s)); } };
}

const ready = () => screen.findByRole('log', { name: 'Messages' });
const bodies = () => within(screen.getByRole('list', { name: /oldest first/ })).getAllByRole('listitem').map((li) => li.querySelector('.dm-body')?.textContent);
const editBox = () => screen.getByRole<HTMLTextAreaElement>('textbox', { name: 'Edit message' });
const saveEdit = () => fireEvent.click(screen.getByRole('button', { name: 'Save' }));
const editWarning = /This message changed while you were editing/;

function sendLine(body: string) {
  fireEvent.change(screen.getByRole('textbox', { name: 'Message to Grace' }), { target: { value: body } });
  fireEvent.click(screen.getByRole('button', { name: 'Send' }));
}

const pendingRow = (body: string) => within(screen.getByText(body, { exact: true }).closest('li') as HTMLElement);

function beginEdit(text: string) {
  fireEvent.click(screen.getByRole('button', { name: /^More actions for your message/ }));
  fireEvent.click(screen.getByRole('menuitem', { name: 'Edit' }));
  const box = editBox();
  fireEvent.change(box, { target: { value: text } });
  return box;
}

function receiveEdit(f: Fake, body: string, revision = 8) {
  const message = { ...ownMessage(), revision, body, edited_at: '2026-11-19T09:20:00.000Z' };
  act(() => { f.frames({ type: 'edited', frame: { schema: 'conch.dm_message_edited.v1', message } }); });
}

beforeEach(() => {
  Object.defineProperty(document, 'visibilityState', { value: 'visible', configurable: true });
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  if (readerZone === undefined) delete process.env.TZ;
  else process.env.TZ = readerZone;
});

describe('the transcript', () => {
  it('stores two quick sends in composer order when the first is slow', async () => {
    const first = later<undefined>();
    const stored: string[] = [];
    const send = vi.fn<DmApi['send']>(async (_id, request) => {
      if (request.body === 'First line') await first.promise;
      stored.push(request.body);
      return { ok: true, message: { ...ownMessage(), id: 4400 + stored.length, body: request.body, client_nonce: request.client_nonce } };
    });
    mount(fake({ send }));
    await ready();
    sendLine('First line');
    sendLine('Second line');
    await act(async () => { first.resolve(undefined); await first.promise; });
    expect(stored).toEqual(['First line', 'Second line']);
    expect(bodies().slice(-2)).toEqual(stored);
  });

  it('starts an empty lane in the same tick, draws both lines, and lets the next request go after three seconds', async () => {
    const first = later<Awaited<ReturnType<DmApi['send']>>>();
    const second = later<Awaited<ReturnType<DmApi['send']>>>();
    const send = vi.fn<DmApi['send']>().mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise);
    mount(fake({ send }));
    await ready();
    vi.useFakeTimers();
    sendLine('Waiting for an answer');
    expect(send).toHaveBeenCalledTimes(1);
    sendLine('Next in line');
    expect(bodies().slice(-2)).toEqual(['Waiting for an answer', 'Next in line']);
    expect(pendingRow('Next in line').getByText('Sending…')).toBeDefined();
    await act(async () => { await vi.advanceTimersByTimeAsync(2999); });
    expect(send).toHaveBeenCalledTimes(1);
    await act(async () => { await vi.advanceTimersByTimeAsync(1); });
    expect(send.mock.calls.map(([, request]) => request.body)).toEqual(['Waiting for an answer', 'Next in line']);
  });

  it('keeps a lane through a channel and another DM, which can send independently', async () => {
    const first = later<Awaited<ReturnType<DmApi['send']>>>();
    const queued = later<Awaited<ReturnType<DmApi['send']>>>();
    const send = vi.fn<DmApi['send']>().mockReturnValueOnce(first.promise).mockResolvedValueOnce({ ok: false, failure: 'rate_limited' }).mockReturnValueOnce(queued.promise);
    const f = fake({ send });
    const view = (id: number | null) => <DmProvider api={f.api} scope={scope} me={me}>{id === null ? <p>Channel</p> : <DmRoute conversationId={id} />}</DmProvider>;
    const { rerender } = render(view(12));
    await ready();
    sendLine('First to Grace');
    sendLine('Second to Grace');
    rerender(view(null));
    rerender(view(14));
    await ready();
    sendLine('A different conversation');
    expect(send.mock.calls.map(([id, request]) => [id, request.body])).toEqual([[12, 'First to Grace'], [14, 'A different conversation']]);
    rerender(view(null));
    await act(async () => { first.resolve({ ok: true, message: ownMessage() }); await first.promise; });
    expect(send.mock.calls.map(([id, request]) => [id, request.body])).toEqual([[12, 'First to Grace'], [14, 'A different conversation'], [12, 'Second to Grace']]);
    rerender(view(12));
    await ready();
    expect(pendingRow('Second to Grace').getByText('Sending…')).toBeDefined();
    await act(async () => { queued.resolve({ ok: false, failure: 'unconfirmed' }); await queued.promise; });
    expect(pendingRow('Second to Grace').getByRole('button', { name: 'Retry' })).toBeDefined();
    expect(send).toHaveBeenCalledTimes(3);
  });

  it.each(['rate_limited', 'unconfirmed'] as const)('puts a %s Retry at the end using its original nonce', async (failure) => {
    const first = later<Awaited<ReturnType<DmApi['send']>>>();
    const second = later<Awaited<ReturnType<DmApi['send']>>>();
    const third = later<Awaited<ReturnType<DmApi['send']>>>();
    const send = vi.fn<DmApi['send']>().mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise).mockReturnValueOnce(third.promise)
      .mockResolvedValueOnce({ ok: false, failure });
    mount(fake({ send }));
    await ready();
    sendLine('Needs another try');
    sendLine('Already waiting');
    sendLine('Also waiting');
    await act(async () => { first.resolve({ ok: false, failure }); await first.promise; });
    const failed = pendingRow('Needs another try');
    expect(failed.getByRole('button', { name: 'Discard' })).toBeDefined();
    fireEvent.click(failed.getByRole('button', { name: 'Retry' }));
    expect(bodies().slice(-3)).toEqual(['Already waiting', 'Also waiting', 'Needs another try']);
    expect(send).toHaveBeenCalledTimes(2);
    await act(async () => { second.resolve({ ok: true, message: ownMessage() }); await second.promise; });
    expect(send).toHaveBeenCalledTimes(3);
    await act(async () => { third.resolve({ ok: true, message: ownMessage() }); await third.promise; });
    expect(send.mock.calls.map(([, request]) => request.body)).toEqual(['Needs another try', 'Already waiting', 'Also waiting', 'Needs another try']);
    expect(send.mock.calls[3]).toEqual(send.mock.calls[0]);
    fireEvent.click(pendingRow('Needs another try').getByRole('button', { name: 'Discard' }));
    expect(screen.queryByText('Needs another try')).toBeNull();
  });

  it('checks the sign-in again when the lane starts the next request', async () => {
    const first = later<Awaited<ReturnType<DmApi['send']>>>();
    const send = vi.fn<DmApi['send']>().mockReturnValueOnce(first.promise).mockResolvedValue({ ok: false, failure: 'rate_limited' });
    const credential = vi.spyOn(credentials, 'credentialIsStill').mockReturnValue(true);
    vi.spyOn(credentials, 'credentialMark').mockReturnValue({ credential: 'mark' });
    mount(fake({ send }));
    await ready();
    sendLine('First request');
    sendLine('Still waiting');
    credential.mockReturnValue(false);
    await act(async () => { first.resolve({ ok: true, message: ownMessage() }); await first.promise; });
    expect(send).toHaveBeenCalledTimes(1);
    expect(pendingRow('Still waiting').getByRole('alert').textContent).toBe('Not sent.');
  });

  it.each(['dms_off', 'unavailable', 'unauthorized', 'forbidden'] as const)('holds a queued send when a POST is refused (%s) after leaving the conversation', async (failure) => {
    const first = later<Awaited<ReturnType<DmApi['send']>>>();
    const send = vi.fn<DmApi['send']>().mockReturnValueOnce(first.promise).mockResolvedValue({ ok: false, failure: 'rate_limited' });
    const f = fake({ send });
    const view = (open: boolean) => <DmProvider api={f.api} scope={scope} me={me}>{open ? <DmRoute conversationId={12} /> : null}</DmProvider>;
    const { rerender } = render(view(true));
    await ready();
    sendLine('First request');
    sendLine('Still waiting');
    rerender(view(false));
    await act(async () => { first.resolve({ ok: false, failure }); await first.promise; });
    expect(send).toHaveBeenCalledTimes(1);
    rerender(view(true));
    await ready();
    expect(pendingRow('Still waiting').getByRole('alert').textContent).toBe('Not sent.');
    expect(pendingRow('Still waiting').getByRole('button', { name: 'Retry' })).toBeDefined();
  });

  it.each(['block', 'settings', 'stream break', 'browser outage'] as const)('holds a queued send through a %s and recovery while the transcript is closed', async (change) => {
    const first = later<Awaited<ReturnType<DmApi['send']>>>();
    const send = vi.fn<DmApi['send']>().mockReturnValueOnce(first.promise).mockResolvedValue({ ok: false, failure: 'rate_limited' });
    const f = fake({ send });
    const view = (open: boolean, blocked: readonly number[] = []) => (
      <BlocksProvider value={{ blocked: new Set(blocked), loaded: true, list: [], block: vi.fn(), unblock: vi.fn(), signal: vi.fn() }}>
        <DmProvider api={f.api} scope={scope} me={me}>{open ? <DmRoute conversationId={12} /> : null}</DmProvider>
      </BlocksProvider>
    );
    const { rerender } = render(view(true));
    await ready();
    sendLine('First request');
    sendLine('Still waiting');
    const nonce = screen.getByText('Still waiting').closest('li')?.dataset['pending'];
    rerender(view(false));
    if (change === 'block') rerender(view(false, [conversation().peer_id]));
    else if (change === 'browser outage') fireEvent(window, new Event('offline'));
    else await act(async () => {
      f.frames({ type: change === 'stream break' ? 'lost' : 'settings' });
      await Promise.resolve();
    });
    rerender(view(true));
    await ready();
    expect(pendingRow('Still waiting').getByRole('alert').textContent).toBe('Not sent.');
    await act(async () => { first.resolve({ ok: true, message: ownMessage() }); await first.promise; });
    expect(send).toHaveBeenCalledTimes(1);
    fireEvent.click(pendingRow('Still waiting').getByRole('button', { name: 'Retry' }));
    expect(send.mock.calls[1]?.[1].client_nonce).toBe(nonce);
  });

  it('puts Back, the peer heading and the named Call button in one header', async () => {
    const name = 'bob';
    const f = fake({
      get: vi.fn<DmApi['get']>().mockResolvedValue({ ok: true, value: { ...conversation(), peer_name: name } }),
      snapshot: vi.fn<DmApi['snapshot']>().mockResolvedValue({ ok: true, value: snapshotNaming(name) }),
    });
    const invite = vi.fn<PrivateCallAPI['invite']>();
    const calls: PrivateCallAPI = {
      subscribe: vi.fn(),
      history: vi.fn().mockResolvedValue({ calls: [] }),
      invite,
      action: vi.fn(),
    };
    const close = vi.fn();
    render(
      <PrivateCallProvider scope={{ origin: 'https://a.example', account: me }} options={{ api: calls }} channelVoice={{ isBusy: () => false, leave: () => Promise.resolve() }}>
        <DmProvider api={f.api} scope={scope} me={me}>
          <DmRoute conversationId={12} onClose={close} />
        </DmProvider>
      </PrivateCallProvider>,
    );
    const conversationRegion = within(await screen.findByRole('region', { name: 'Conversation with bob' }));
    const call = conversationRegion.getByRole('button', { name: 'Call bob' });
    const header = call.closest('header');
    if (header === null) throw new Error('Missing the DM header');
    const back = within(header).getByRole('button', { name: 'Back' });
    expect(within(header).getByRole('heading', { name })).toBeDefined();
    expect(call.textContent).toBe('Call bob');
    fireEvent.click(back);
    expect(close).toHaveBeenCalledOnce();
    expect(invite).not.toHaveBeenCalled();
  });

  it('shows the peer and the history oldest first, each message under its author', async () => {
    const f = fake();
    mount(f);
    await ready();
    const heading = screen.getByRole('heading', { name: 'Grace' });
    expect(heading.parentElement?.querySelector('.avatar')?.getAttribute('data-initial')).toBe('G');
    expect(bodies()).toEqual(['Sure. Here is the draft.', 'Thanks, reading it now.']);
    const rows = screen.getAllByRole('listitem');
    const history = fixture<ListDMMessagesResponseV1>('list-dm-messages-response-v1');
    for (const [index, name] of ['You', 'Grace'].entries()) {
      const row = rows[index];
      expect(row?.querySelector('.avatar')?.getAttribute('data-initial')).toBe(name[0]);
      expect(row?.querySelector('.msg-head .author')?.textContent).toBe(name);
      expect(row?.querySelector('.msg-head time')?.getAttribute('datetime')).toBe(history.messages.at(-index - 1)?.created_at);
    }
  });

  it('moves existing message times to a new reader zone without losing the draft', async () => {
    process.env.TZ = 'UTC';
    mount(fake());
    await ready();
    const own = screen.getByText('Sure. Here is the draft.').closest('li');
    if (own === null) throw new Error('Missing the own-message row');
    expect(own.querySelector('.msg-head time')?.textContent).toBe('09:05');
    const box = screen.getByRole<HTMLTextAreaElement>('textbox', { name: 'Message to Grace' });
    fireEvent.change(box, { target: { value: 'half typed' } });

    process.env.TZ = 'America/Los_Angeles';
    fireEvent.focus(window);
    expect(own.querySelector('.msg-head time')?.textContent).toBe('01:05');
    expect(own.querySelector('.msg-head time')?.getAttribute('title')).toBe('Nov 19, 2026, 01:05');
    expect(within(own).getByRole('button', { name: 'More actions for your message from 01:05' })).toBeDefined();
    expect(screen.getByRole('textbox', { name: 'Message to Grace' })).toBe(box);
    expect(box.value).toBe('half typed');
  });

  it('names your own messages by your display name and initial, not "You" (issue #3126)', async () => {
    const f = fake();
    render(<DmTranscript conversationId={12} api={f.api} scope={scope} viewer={me} viewerName="Ada" draft="" onDraft={() => undefined} />);
    await ready();
    const own = screen.getAllByRole('listitem')[0];
    expect(own?.querySelector('.msg-head .author')?.textContent).toBe('Ada');
    expect(own?.querySelector('.avatar')?.getAttribute('data-initial')).toBe('A');
    expect(screen.getAllByRole('listitem')[1]?.querySelector('.msg-head .author')?.textContent).toBe('Grace');
  });

  it('shows Edit and Remove only in the keyboard-reachable message menu', async () => {
    mount(fake());
    const log = within(await ready());
    expect(log.queryByText('Edit')).toBeNull();
    expect(log.queryByText('Remove')).toBeNull();
    const opener = log.getByRole('button', { name: /^More actions for your message/ });
    expect(opener.tabIndex).toBe(0);
    opener.focus();
    fireEvent.click(opener);
    const menu = within(log.getByRole('menu'));
    const edit = menu.getByRole('menuitem', { name: 'Edit' });
    const remove = menu.getByRole('menuitem', { name: 'Remove' });
    expect(document.activeElement).toBe(edit);
    fireEvent.keyDown(edit, { key: 'ArrowDown' });
    expect(document.activeElement).toBe(remove);
    fireEvent.keyDown(remove, { key: 'Escape' });
    expect(log.queryByRole('menu')).toBeNull();
    expect(document.activeElement).toBe(opener);
  });

  it.each(['live', 'reconnect'] as const)('focuses the tombstone when a %s removal dismisses the focused menu', async (source) => {
    const message = { ...ownMessage(), revision: 7, removed: true, body: removedBody, file_ids: undefined };
    const changes = vi.fn<DmApi['changes']>().mockResolvedValue({ ok: true, value: { messages: [message] } });
    const f = fake({ changes });
    mount(f);
    const log = within(await ready());
    fireEvent.click(log.getByRole('button', { name: /^More actions for your message/ }));
    expect(document.activeElement).toBe(log.getByRole('menuitem', { name: 'Edit' }));
    act(() => {
      if (source === 'live') f.frames({ type: 'removed', frame: { schema: 'conch.dm_message_removed.v1', message } });
      else f.frames({ type: 'poll' });
    });
    const tombstone = await log.findByText(removedBody);
    expect(log.queryByRole('menu')).toBeNull();
    expect(document.activeElement).toBe(tombstone.closest('li'));
  });

  it('keeps the name of a historical author as the conversation holds it, and says Former member when it holds none', async () => {
    const f = fake({ get: vi.fn(() => Promise.resolve({ ok: true as const, value: { ...conversation(), peer_name: undefined } })) });
    mount(f);
    await ready();
    expect(screen.getByRole('heading', { name: 'Former member' })).toBeDefined();
    expect(screen.getAllByRole('listitem')[1]?.textContent).toContain('Former member');
  });

  it('pages older history and merges it without a duplicate', async () => {
    const older = { ...peerMessage(), id: 4300, revision: 1, body: 'Earlier' };
    const history = vi.fn((_c: number, q: { before?: number }) =>
      Promise.resolve({ ok: true as const, value: q.before === undefined ? fixture<never>('list-dm-messages-response-v1') : { order: 'desc' as const, messages: [older, ownMessage()] } }),
    );
    const f = fake({ history: history as unknown as DmApi['history'] });
    mount(f);
    await ready();
    fireEvent.click(screen.getByRole('button', { name: 'Load earlier messages' }));
    await waitFor(() => { expect(bodies()).toEqual(['Earlier', 'Sure. Here is the draft.', 'Thanks, reading it now.']); });
    expect(history).toHaveBeenLastCalledWith(12, { order: 'desc', before: 4305 });
    expect(screen.queryByRole('button', { name: 'Load earlier messages' })).toBeNull();
  });

  it('does not scroll to the newest message when loading earlier history', async () => {
    const earlier = { ...peerMessage(), id: 4300, revision: 1, body: 'Earlier' };
    const history = vi.fn<DmApi['history']>()
      .mockResolvedValueOnce({ ok: true, value: { order: 'desc', messages: [peerMessage()], next_before: 4310 } })
      .mockResolvedValueOnce({ ok: true, value: { order: 'desc', messages: [earlier] } });
    mount(fake({ history }));
    const log = await ready();
    const scrollTo = vi.fn();
    Object.defineProperty(log, 'scrollTo', { value: scrollTo });
    // The first render's scroll to the newest message runs in an effect that may
    // not have flushed when the log appeared. Flush it, then count only what
    // loading earlier history adds.
    await act(async () => {});
    scrollTo.mockClear();
    fireEvent.click(screen.getByRole('button', { name: 'Load earlier messages' }));
    await screen.findByText('Earlier');
    expect(scrollTo).not.toHaveBeenCalled();
  });

  // Only what is sent from this box takes a reader who is further up to it. An
  // older send that failed is the newest pending one again each time a later
  // one is confirmed or discarded: that is no send.
  it.each(['confirmed', 'discarded'])('leaves a reader further up in place when a send is %s', async (how) => {
    let observed = () => {};
    vi.stubGlobal('ResizeObserver', class {
      constructor(callback: () => void) { observed = callback; }
      observe() {}
      disconnect() {}
    });
    const late = later<Awaited<ReturnType<DmApi['send']>>>();
    mount(fake({ send: vi.fn<DmApi['send']>().mockResolvedValueOnce({ ok: false, failure: 'rate_limited' }).mockReturnValueOnce(late.promise).mockResolvedValue({ ok: false, failure: 'rate_limited' }) }));
    const log = await ready();
    const scrollTo = vi.fn();
    Object.defineProperty(log, 'scrollTo', { value: scrollTo });
    Object.defineProperty(log, 'scrollHeight', { value: 1000 });
    Object.defineProperty(log, 'clientHeight', { value: 300 });
    const send = async (body: string) => {
      fireEvent.change(screen.getByRole('textbox'), { target: { value: body } });
      fireEvent.click(screen.getByRole('button', { name: 'Send' }));
      await act(async () => {});
    };
    await send('first');
    await send('second');
    const waiting = () => log.querySelectorAll('.pending');
    expect(waiting()).toHaveLength(2);
    const answer = (result: Awaited<ReturnType<DmApi['send']>>) => act(async () => {
      late.resolve(result);
      await Promise.resolve();
    });
    if (how === 'discarded') await answer({ ok: false, failure: 'rate_limited' });
    act(observed);
    log.scrollTop = 100;
    fireEvent.scroll(log);
    scrollTo.mockClear();
    if (how === 'confirmed') await answer({ ok: true, message: { ...ownMessage(), id: 5000, revision: 90, body: 'second' } });
    else fireEvent.click(screen.getAllByRole('button', { name: 'Discard' })[1] as HTMLElement);
    expect(waiting()).toHaveLength(1);
    expect(scrollTo).not.toHaveBeenCalled();
    await send('third');
    expect(scrollTo).toHaveBeenCalled();
  });

  // A direct message counts as read where a channel's does: at the end of the
  // log. What comes in below the view waits for the reader.
  it('marks a message that came in below the view read only once the reader has reached it', async () => {
    let observed = () => {};
    vi.stubGlobal('ResizeObserver', class {
      constructor(callback: () => void) { observed = callback; }
      observe() {}
      disconnect() {}
    });
    const f = fake();
    const done = vi.fn();
    const view = (missed: string | null) => <DmTranscript conversationId={12} api={f.api} scope={scope} viewer={me} draft="" onDraft={() => undefined} missedCall={missed} onMissedCallRead={done} />;
    const { rerender } = render(view(null));
    const log = await ready();
    // Nobody sees a log without a height.
    await act(async () => {});
    expect(f.api.markRead).not.toHaveBeenCalled();
    // The newest message ends where the log does.
    Object.defineProperty(log, 'scrollHeight', { value: 1000 });
    Object.defineProperty(log, 'clientHeight', { value: 300 });
    let at = 0;
    Object.defineProperty(log, 'scrollTop', { get: () => at, set: (to: number) => { at = Math.min(to, 700); } });
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
      if (this === log) return new DOMRect(0, 0, 200, 300);
      const last = this.parentElement?.lastElementChild === this;
      return new DOMRect(0, (last ? 950 : 0) - log.scrollTop, 200, 50);
    });
    act(observed);
    // Opening reads up to the newest message.
    const opened = 4310;
    await waitFor(() => { expect(f.api.markRead).toHaveBeenCalledExactlyOnceWith(12, opened); });
    const scrolled = (top: number) => {
      log.scrollTop = top;
      fireEvent.scroll(log);
    };
    const receive = async (id: number) => {
      act(() => { f.frames({ type: 'message', message: { ...peerMessage(), id, revision: id, body: `Message ${String(id)}` } }); });
      await screen.findByText(`Message ${String(id)}`);
      await act(async () => {});
    };
    scrolled(100);
    await receive(5000);
    await receive(5001);
    expect(f.api.markRead).toHaveBeenCalledTimes(1);
    // A call they missed is seen all the same: the mark stays where it is.
    vi.spyOn(document, 'hasFocus').mockReturnValue(true);
    fireEvent.focus(window);
    rerender(view('entry-1'));
    await waitFor(() => { expect(done).toHaveBeenCalledWith('entry-1'); });
    expect(vi.mocked(f.api.markRead).mock.calls.slice(1)).toEqual([[12, opened]]);
    scrolled(500);
    await act(async () => {});
    expect(f.api.markRead).toHaveBeenCalledTimes(2);
    scrolled(700);
    await waitFor(() => { expect(f.api.markRead).toHaveBeenLastCalledWith(12, 5001); });
    // At the end, the next one is read as it comes.
    await receive(5002);
    await waitFor(() => { expect(f.api.markRead).toHaveBeenLastCalledWith(12, 5002); });
  });

  it('moves focus into the last page of history when the focused paging button disappears', async () => {
    mount(fake({ history: vi.fn<DmApi['history']>()
      .mockResolvedValueOnce({ ok: true, value: { order: 'desc', messages: [ownMessage()], next_before: 4305 } })
      .mockResolvedValueOnce({ ok: true, value: { order: 'desc', messages: [{ ...peerMessage(), body: 'Earlier' }] } }),
    }));
    await ready();
    const older = screen.getByRole('button', { name: 'Load earlier messages' });
    older.focus();
    fireEvent.click(older);
    const result = await screen.findByText('Earlier');
    expect(document.activeElement).toBe(result.closest('li'));
  });

  it('retries a transient read-mark failure after a successful poll with no new messages', async () => {
    const markRead = vi.fn<DmApi['markRead']>()
      .mockResolvedValueOnce({ ok: false, failure: 'network' })
      .mockResolvedValue({ ok: true, value: { ...fixture<DMReadStateV1>('dm-read-state-v1'), last_read_id: 4310 } });
    const f = fake({ markRead });
    mount(f);
    await ready();
    // The mark is sent by an effect after the log first renders; wait for it
    // rather than read the mock in the tick the log appears.
    await waitFor(() => { expect(markRead.mock.calls).toEqual([[12, 4310]]); });
    act(() => { f.frames({ type: 'poll' }); });
    await waitFor(() => { expect(markRead.mock.calls).toEqual([[12, 4310], [12, 4310]]); });
    act(() => { f.frames({ type: 'poll' }); });
    // A mark already acknowledged is not sent again: let the poll settle, then count.
    await act(async () => { await new Promise<void>((resolve) => { setTimeout(resolve, 0); }); });
    expect(markRead).toHaveBeenCalledTimes(2);
  });

  it('keeps history and removal after a local block while hiding write controls and Retry', async () => {
    const f = fake({ send: vi.fn<DmApi['send']>().mockResolvedValue({ ok: false, failure: 'unconfirmed' }) });
    const view = (ids: number[]) => {
      const blocks: Blocks = {
        blocked: new Set(ids), list: [], loaded: true,
        block: () => Promise.resolve(false), unblock: () => Promise.resolve(false), signal: () => undefined,
      };
      return (
        <BlocksProvider value={blocks}>
          <DmTranscript conversationId={12} api={f.api} scope={scope} viewer={me} draft="hello" onDraft={() => undefined} />
        </BlocksProvider>
      );
    };
    const { rerender } = render(view([]));
    await ready();
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    await screen.findByRole('button', { name: 'Retry' });
    const opener = screen.getByRole('button', { name: /^More actions for your message/ });
    fireEvent.click(opener);
    expect(document.activeElement).toBe(screen.getByRole('menuitem', { name: 'Edit' }));
    rerender(view([conversation().peer_id]));
    expect(screen.queryByRole('button', { name: 'Send' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
    expect(screen.queryByRole('menu')).toBeNull();
    expect(document.activeElement).toBe(opener);
    fireEvent.click(opener);
    expect(screen.queryByRole('menuitem', { name: 'Edit' })).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole('menuitem', { name: 'Remove' }));
    expect(bodies()).toContain('Thanks, reading it now.');
    rerender(view([]));
    expect(screen.queryByRole('menu')).toBeNull();
    expect(document.activeElement).toBe(opener);
  });

  it.each(['not_sent', 'unconfirmed'] as const)('keeps the author, avatar and time when a pending send ends as %s', async (failure) => {
    const answer = later<Awaited<ReturnType<DmApi['send']>>>();
    mount(fake({ send: vi.fn<DmApi['send']>().mockReturnValue(answer.promise) }), 12, 'hello');
    const log = within(await ready());
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    const row = log.getByText('hello', { exact: true }).closest('li');
    const time = row?.querySelector('.msg-head time');
    expect(time?.getAttribute('datetime')).toBeTruthy();
    expect(row?.querySelector('.msg-head .author')?.textContent).toBe('You');
    expect(row?.querySelector('.avatar')?.getAttribute('data-initial')).toBe('Y');
    expect(log.getByRole('status').textContent).toBe('Sending…');
    await act(async () => { answer.resolve({ ok: false, failure }); await answer.promise; });
    expect(log.getByRole('alert').closest('li')).toBe(row);
    expect(row?.querySelector('.msg-head time')).toBe(time);
    expect(log.getByRole('button', { name: 'Retry' })).toBeDefined();
  });

  it('never offers Retry for a definitively refused send after reopening the transcript', async () => {
    const f = fake({ send: vi.fn<DmApi['send']>().mockResolvedValue({ ok: false, failure: 'unavailable' }) });
    const view = (id: number) => <DmProvider api={f.api} scope={scope} me={me}><DmRoute conversationId={id} /></DmProvider>;
    const { rerender } = render(view(12));
    await ready();
    fireEvent.change(screen.getByRole('textbox', { name: 'Message to Grace' }), { target: { value: 'hello' } });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    await screen.findByRole('button', { name: 'Discard' });
    rerender(view(13));
    rerender(view(12));
    await screen.findByRole('button', { name: 'Discard' });
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
  });

  it('queues a DM with a secure nonce when randomUUID is unavailable on plain HTTP', async () => {
    vi.stubGlobal('crypto', { getRandomValues: globalThis.crypto.getRandomValues.bind(globalThis.crypto) });
    try {
      const f = fake();
      mount(f, 12, 'hello');
      await ready();
      fireEvent.click(screen.getByRole('button', { name: 'Send' }));
      const sent = vi.mocked(f.api.send).mock.calls[0];
      expect(sent?.[0]).toBe(12);
      expect(sent?.[1].body).toBe('hello');
      expect(sent?.[1].client_nonce).toMatch(/^[A-Za-z0-9_-]{32,}$/);
      await act(async () => {});
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('uses the native save dialog for a DM file when available', async () => {
    mockOperationAvailability({ dmFileMeta: true, dmFileBytes: true });
    const saveFile = vi.fn(() => Promise.resolve({ ok: true as const, value: null }));
    const base = fake({ fileBytes: vi.fn<DmApi['fileBytes']>().mockResolvedValue({ ok: false, failure: 'network' }) });
    mount({ ...base, api: { ...base.api, saveFile } });
    const download = await screen.findByRole('button', { name: /^Download / });
    fireEvent.click(download);
    expect(saveFile).toHaveBeenCalledExactlyOnceWith(12, 41);
    expect(base.api.fileBytes).not.toHaveBeenCalled();
    await act(async () => {});
  });

  it('focuses the message editor or safe removal answer and restores the opening control on Escape', async () => {
    mount(fake());
    await ready();
    const more = () => screen.getByRole('button', { name: /^More actions for your message/ });
    more().focus();
    fireEvent.click(more());
    fireEvent.click(screen.getByRole('menuitem', { name: 'Edit' }));
    const box = screen.getByRole('textbox', { name: 'Edit message' });
    expect(document.activeElement).toBe(box);
    fireEvent.keyDown(box, { key: 'Escape' });
    expect(document.activeElement).toBe(more());
    fireEvent.click(more());
    fireEvent.click(screen.getByRole('menuitem', { name: 'Remove' }));
    const keep = screen.getByRole('button', { name: 'Keep' });
    expect(document.activeElement).toBe(keep);
    fireEvent.keyDown(keep, { key: 'Escape' });
    expect(document.activeElement).toBe(more());
  });

  it('refuses a whitespace-only message as channels do, and sends text with its nonce', async () => {
    const f = fake();
    const { typed } = mount(f);
    await ready();
    const box = screen.getByRole('textbox', { name: 'Message to Grace' });
    fireEvent.change(box, { target: { value: '   ' } });
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Send' }).disabled).toBe(true);
    fireEvent.keyDown(box, { key: 'Enter' });
    expect(f.api.send).not.toHaveBeenCalled();
    fireEvent.change(box, { target: { value: 'hello' } });
    fireEvent.keyDown(box, { key: 'Enter' });
    await waitFor(() => { expect(f.api.send).toHaveBeenCalledTimes(1); });
    const request = vi.mocked(f.api.send).mock.calls[0]?.[1];
    expect(request?.body).toBe('hello');
    expect(request?.client_nonce).toMatch(/^[A-Za-z0-9_-]+$/);
    expect(typed.at(-1)).toBe('');
  });

  it('shows one row when the live copy arrives before the send’s own answer (concurrent send and reconnect)', async () => {
    const answer = later<{ ok: true; message: DMMessageV1 }>();
    const mine = { ...ownMessage(), id: 4311, revision: 7, file_ids: undefined, body: 'hello' };
    const f = fake({ send: vi.fn(() => answer.promise) as unknown as DmApi['send'] });
    mount(f);
    await ready();
    fireEvent.change(screen.getByRole('textbox', { name: 'Message to Grace' }), { target: { value: 'hello' } });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    const nonce = vi.mocked(f.api.send).mock.calls[0]?.[1].client_nonce;
    expect(screen.getByText('Sending…')).toBeDefined();
    // The socket comes back with the author's copy first.
    act(() => { f.frames({ type: 'message', message: { ...mine, client_nonce: nonce } }); });
    expect(screen.queryByText('Sending…')).toBeNull();
    await act(async () => { answer.resolve({ ok: true, message: { ...mine, client_nonce: nonce } }); await answer.promise; });
    expect(bodies().filter((b) => b === 'hello')).toHaveLength(1);
  });

  it('keeps an unconfirmed send with Retry, which sends the same nonce again', async () => {
    const send = vi.fn<DmApi['send']>()
      .mockResolvedValueOnce({ ok: false, failure: 'unconfirmed' })
      .mockResolvedValueOnce({ ok: true, message: { ...ownMessage(), id: 4311, revision: 7, body: 'hello' } });
    const f = fake({ send });
    mount(f);
    await ready();
    fireEvent.change(screen.getByRole('textbox', { name: 'Message to Grace' }), { target: { value: 'hello' } });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    expect((await screen.findByRole('alert')).textContent).toContain('Not confirmed');
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await waitFor(() => { expect(send).toHaveBeenCalledTimes(2); });
    expect(send.mock.calls[1]?.[1].client_nonce).toBe(send.mock.calls[0]?.[1].client_nonce);
    await waitFor(() => { expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull(); });
    expect(bodies().filter((b) => b === 'hello')).toHaveLength(1);
  });

  it('tells a send that never went out as not sent, and keeps it with Retry on the same nonce', async () => {
    const send = vi.fn<DmApi['send']>()
      .mockResolvedValueOnce({ ok: false, failure: 'not_sent' })
      .mockResolvedValueOnce({ ok: true, message: { ...ownMessage(), id: 4311, revision: 7, body: 'hello' } });
    const f = fake({ send });
    mount(f);
    await ready();
    fireEvent.change(screen.getByRole('textbox', { name: 'Message to Grace' }), { target: { value: 'hello' } });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    const alert = (await screen.findByRole('alert')).textContent;
    expect(alert).toContain('Not sent.');
    expect(alert).not.toContain('may not have been sent');
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await waitFor(() => { expect(send).toHaveBeenCalledTimes(2); });
    expect(send.mock.calls[1]?.[1].client_nonce).toBe(send.mock.calls[0]?.[1].client_nonce);
  });

  it('keeps the send and its attachments when the reply arrives after switching routes', async () => {
    mockOperationAvailability({ uploadDmFile: true });
    const answer = later<Awaited<ReturnType<DmApi['send']>>>();
    const send = vi.fn<DmApi['send']>()
      .mockReturnValueOnce(answer.promise)
      .mockResolvedValueOnce({ ok: true, message: { ...ownMessage(), id: 4311, revision: 7, body: 'draft.pdf' } });
    const f = fake({ send });
    const page = (id: number) => <DmProvider api={f.api} scope={scope} me={me}><DmRoute conversationId={id} /></DmProvider>;
    const { rerender } = render(page(12));
    await ready();
    fireEvent.change(screen.getByLabelText('Attach a file'), { target: { files: [new File(['x'], 'draft.pdf')] } });
    await screen.findByRole('list', { name: 'Attached files' });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    rerender(page(14));
    await ready();
    await act(async () => { answer.resolve({ ok: false, failure: 'unconfirmed' }); await answer.promise; });
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
    rerender(page(12));
    fireEvent.click(await screen.findByRole('button', { name: 'Retry' }));
    await waitFor(() => { expect(send).toHaveBeenCalledTimes(2); });
    expect(send.mock.calls[1]).toEqual(send.mock.calls[0]);
    expect(send.mock.calls[1]?.[1].file_ids).toEqual([41]);
  });

  it('says one generic line when the peer cannot be reached, whatever the reason, and stops offering the composer', async () => {
    const f = fake({ send: vi.fn(() => Promise.resolve({ ok: false as const, failure: 'unavailable' as const })) });
    mount(f);
    await ready();
    fireEvent.change(screen.getByRole('textbox', { name: 'Message to Grace' }), { target: { value: 'hi' } });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    await waitFor(() => { expect(screen.queryByRole('textbox', { name: 'Message to Grace' })).toBeNull(); });
    const lines = screen.getAllByText("Can't send a message to this person");
    expect(lines.length).toBeGreaterThan(0);
    expect(document.body.textContent).not.toMatch(/block|preference|disabled|switch/i);
    // History stays readable.
    expect(bodies()).toContain('Thanks, reading it now.');
  });

  it.each([true, false])('restores the composer after the peer unblocks the viewer (peer replied: %s)', async (replied) => {
    const reply = { ...peerMessage(), id: 4311, revision: 7, body: 'Ready to talk again' };
    const sent = { ...ownMessage(), id: 4312, revision: replied ? 8 : 7, body: 'Welcome back' };
    const f = fake({
      changes: vi.fn<DmApi['changes']>().mockResolvedValue({ ok: true, value: { messages: replied ? [reply] : [] } }),
      send: vi.fn<DmApi['send']>()
        .mockResolvedValueOnce({ ok: false, failure: 'unavailable' })
        .mockResolvedValueOnce({ ok: true, message: sent }),
    });
    mount(f, 12, 'Hello');
    const log = await ready();
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    await screen.findByRole('button', { name: 'Discard' });
    expect(screen.queryByRole('textbox', { name: 'Message to Grace' })).toBeNull();

    await act(async () => {
      f.frames({ type: 'poll' });
      await Promise.resolve();
    });
    expect(bodies().includes(reply.body)).toBe(replied);
    expect(screen.getByRole('log', { name: 'Messages' })).toBe(log);
    fireEvent.change(screen.getByRole('textbox', { name: 'Message to Grace' }), { target: { value: sent.body } });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    await waitFor(() => { expect(bodies()).toContain(sent.body); });
  });

  it.each([true, false])('restores the composer when the snapshot reports DMs back on (polled while off: %s)', async (polledWhileOff) => {
    let enabled = true;
    const f = fake({
      snapshot: vi.fn<DmApi['snapshot']>(() => Promise.resolve({ ok: true, value: { ...snapshot(), dms_enabled: enabled } })),
      send: vi.fn<DmApi['send']>().mockResolvedValue({ ok: false, failure: 'dms_off' }),
    });
    render(<DmProvider api={f.api} scope={scope} me={me}><DmRoute conversationId={12} /></DmProvider>);
    const log = await ready();
    enabled = false;
    fireEvent.change(screen.getByRole('textbox', { name: 'Message to Grace' }), { target: { value: 'Hello' } });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    await screen.findByText('Direct messages are off.', { selector: '.banner' });
    expect(screen.queryByRole('textbox', { name: 'Message to Grace' })).toBeNull();
    if (polledWhileOff) {
      await act(async () => {
        f.frames({ type: 'poll' });
        await Promise.resolve();
      });
      expect(screen.queryByRole('textbox', { name: 'Message to Grace' })).toBeNull();
    }

    enabled = true;
    await act(async () => {
      f.frames({ type: 'poll' });
      await Promise.resolve();
    });
    await waitFor(() => { expect(screen.queryByText('Direct messages are off.', { selector: '.banner' })).toBeNull(); });
    expect(screen.getByRole('textbox', { name: 'Message to Grace' })).toBeDefined();
    expect(screen.getByRole('log', { name: 'Messages' })).toBe(log);
  });

  // The stream's signal, and nothing else, says that DMs were turned off or on
  // (#3782): no poll, no focus, no reload.
  describe('told that direct messages were turned off and on', () => {
    const banner = () => screen.queryByText('Direct messages are off.', { selector: '.banner' });
    const box = () => screen.queryByRole<HTMLTextAreaElement>('textbox', { name: 'Message to Grace' });
    function open(over: Partial<DmApi> = {}) {
      let enabled = true;
      const f = fake({
        snapshot: vi.fn<DmApi['snapshot']>(() => Promise.resolve({ ok: true, value: { ...snapshot(), dms_enabled: enabled } })),
        ...over,
      });
      const calls: PrivateCallAPI = {
        subscribe: (where, receive) => {
          receive({ scope: where, connection: 1, connecting: true });
          receive({ scope: where, connection: 1, frame: fixture('private-call-snapshot-v1-idle') });
        },
        history: vi.fn().mockResolvedValue({ calls: [] }),
        invite: vi.fn<PrivateCallAPI['invite']>(),
        action: vi.fn(),
      };
      render(
        <PrivateCallProvider scope={{ origin: 'https://a.example', account: me }} options={{ api: calls }} channelVoice={{ isBusy: () => false, leave: () => Promise.resolve() }}>
          <DmProvider api={f.api} scope={scope} me={me}><DmInbox /><DmRoute conversationId={12} /></DmProvider>
        </PrivateCallProvider>,
      );
      const turn = async (on: boolean) => {
        enabled = on;
        await act(async () => {
          f.frames({ type: 'settings' });
          await Promise.resolve();
        });
      };
      return { f, turn };
    }

    it('shows the notice and takes it away, and keeps what was typed', async () => {
      // Start with nothing to mark read, so only the settings frames can refresh the inbox.
      const { f, turn } = open({
        get: vi.fn<DmApi['get']>().mockResolvedValue({ ok: true, value: { ...conversation(), last_read_id: peerMessage().id } }),
      });
      const log = await ready();
      expect(banner()).toBeNull();
      if (box() === null) throw new Error('no composer');
      fireEvent.change(screen.getByRole('textbox', { name: 'Message to Grace' }), { target: { value: 'half a thou' } });
      await turn(false);
      expect(banner()).not.toBeNull();
      expect(box()).toBeNull();
      expect(screen.getByRole('log', { name: 'Messages' })).toBe(log);
      await turn(true);
      expect(banner()).toBeNull();
      expect(box()?.value).toBe('half a thou');
      // It costs one read each: the history is not read again.
      expect(f.api.snapshot).toHaveBeenCalledTimes(3);
      expect(f.api.history).toHaveBeenCalledTimes(1);
      expect(f.api.changes).not.toHaveBeenCalled();
    });

    it('takes the Call button with it', async () => {
      const { turn } = open();
      await ready();
      const call = () => screen.getByRole<HTMLButtonElement>('button', { name: 'Call Grace' }).disabled;
      expect(call()).toBe(false);
      await turn(false);
      expect(call()).toBe(true);
      await turn(true);
      expect(call()).toBe(false);
    });

    it.each([true, false])('puts an edit away and brings it back as it was typed (the writer moved on: %s)', async (moved) => {
      const { f, turn } = open();
      await ready();
      fireEvent.click(screen.getByRole('button', { name: /^More actions for your message/ }));
      fireEvent.click(screen.getByRole('menuitem', { name: 'Edit' }));
      const editor = () => screen.queryByRole<HTMLTextAreaElement>('textbox', { name: 'Edit message' });
      if (editor() === null) throw new Error('no editor');
      fireEvent.change(screen.getByRole('textbox', { name: 'Edit message' }), { target: { value: 'half an edit' } });
      await turn(false);
      expect(editor()).toBeNull();
      const elsewhere = screen.getByRole('button', { name: /^Grace/ });
      if (moved) elsewhere.focus();
      await turn(true);
      expect(editor()?.value).toBe('half an edit');
      expect(document.activeElement).toBe(moved ? elsewhere : editor());
      fireEvent.click(screen.getByRole('button', { name: 'Save' }));
      await waitFor(() => { expect(f.api.edit).toHaveBeenCalledWith(12, 4305, 'half an edit'); });
      await waitFor(() => { expect(editor()).toBeNull(); });
    });

    it('checks the original text when saving an edit brought back by the DM switch', async () => {
      const { f, turn } = open();
      await ready();
      beginEdit('half an edit');
      await turn(false);
      expect(screen.queryByRole('textbox', { name: 'Edit message' })).toBeNull();
      receiveEdit(f, 'from my other device');
      await turn(true);
      expect(editBox().value).toBe('half an edit');
      saveEdit();
      expect(f.api.edit).not.toHaveBeenCalled();
      expect(screen.getByText(editWarning).getAttribute('role')).toBe('status');
      expect(screen.getByText('from my other device')).toBeDefined();
    });

    it('gives the editor the focus when Edit is chosen from the row’s own menu while writing', async () => {
      open();
      await ready();
      screen.getByRole('textbox', { name: 'Message to Grace' }).focus();
      const row = screen.getByRole('button', { name: /^More actions for your message/ }).closest('li');
      if (row === null) throw new Error('no row');
      fireEvent.contextMenu(row);
      fireEvent.click(screen.getByRole('menuitem', { name: 'Edit' }));
      expect(document.activeElement).toBe(screen.getByRole('textbox', { name: 'Edit message' }));
    });

    it('keeps the reason a save failed while direct messages were off', async () => {
      const answer = later<Awaited<ReturnType<DmApi['edit']>>>();
      const { turn } = open({ edit: vi.fn<DmApi['edit']>(() => answer.promise) });
      await ready();
      fireEvent.click(screen.getByRole('button', { name: /^More actions for your message/ }));
      fireEvent.click(screen.getByRole('menuitem', { name: 'Edit' }));
      fireEvent.change(screen.getByRole('textbox', { name: 'Edit message' }), { target: { value: 'half an edit' } });
      fireEvent.click(screen.getByRole('button', { name: 'Save' }));
      await turn(false);
      await act(async () => {
        answer.resolve({ ok: false, failure: 'dms_off' });
        await answer.promise;
      });
      expect(banner()).not.toBeNull();
      expect(screen.queryByRole('alert')).toBeNull();
      await turn(true);
      expect(banner()).toBeNull();
      expect(screen.getByRole('alert').textContent).toBe('The edit was not saved because direct messages were off.');
      expect(screen.getByRole<HTMLTextAreaElement>('textbox', { name: 'Edit message' }).value).toBe('half an edit');
    });

    it.each(['stored', 'refused'] as const)('lets a send under way end as the server answers it: %s', async (end) => {
      const answer = later<Awaited<ReturnType<DmApi['send']>>>();
      const { turn } = open({ send: vi.fn<DmApi['send']>(() => answer.promise) });
      await ready();
      const sent = { ...ownMessage(), id: 4400, revision: 20, body: 'on its way', file_ids: undefined };
      fireEvent.change(screen.getByRole('textbox', { name: 'Message to Grace' }), { target: { value: sent.body } });
      fireEvent.click(screen.getByRole('button', { name: 'Send' }));
      await turn(false);
      expect(screen.getByText(sent.body)).toBeDefined();
      await act(async () => {
        answer.resolve(end === 'stored' ? { ok: true, message: sent } : { ok: false, failure: 'dms_off' });
        await answer.promise;
      });
      expect(screen.getByText(sent.body)).toBeDefined();
      expect(screen.queryByText('Not sent: direct messages were off.') !== null).toBe(end === 'refused');
      await turn(true);
      expect(banner()).toBeNull();
      expect(box()).not.toBeNull();
    });
  });

  it.each(['snapshot', 'list', 'history', 'read mark'] as const)('recovers on the next refresh after a stalled %s', async (kind) => {
    const stalled = later<Response>();
    const calls = vi.fn<typeof fetch>();
    const row = conversation();
    const mark = { ...fixture<DMReadStateV1>('dm-read-state-v1'), last_read_id: row.last_message_id, unread: 0 };
    let snapshots = 0;
    let reads = 0;
    let recovering = false;
    let enabled = true;
    const fetchDm: typeof fetch = (path, init) => {
      const url = new URL(path instanceof Request ? path.url : path, window.location.href);
      switch (`${init?.method ?? 'GET'} ${url.pathname}`) {
        case 'GET /v1/whoami':
          return Promise.resolve(Response.json({ id: me, kind: 'human', name: 'Ada', role: 'member' }));
        case 'GET /v1/dms/snapshot':
          snapshots++;
          if (kind === 'snapshot' && snapshots === 2) return stalled.promise;
          return Promise.resolve(Response.json({ ...snapshot(), dms_enabled: enabled, conversations: kind === 'list' ? [] : [row], more: kind === 'list' }));
        case 'GET /v1/dms':
          if (!recovering) return stalled.promise;
          return Promise.resolve(Response.json({ conversations: url.searchParams.get('state') === 'open' ? [row] : [] }));
        case 'GET /v1/dms/12':
          return Promise.resolve(Response.json(row));
        case 'GET /v1/dms/12/messages':
          if (kind === 'history' && !recovering) return stalled.promise;
          return Promise.resolve(Response.json(fixture<ListDMMessagesResponseV1>('list-dm-messages-response-v1')));
        case 'GET /v1/dms/12/changes':
          return Promise.resolve(Response.json({ messages: [] }));
        case 'PUT /v1/dms/12/read-state':
          if (kind === 'read mark' && ++reads === 1) return stalled.promise;
          return Promise.resolve(Response.json(mark));
        case 'POST /v1/dms/12/messages':
          return Promise.resolve(Response.json({ code: 'dms_off', message: 'Direct messages are off.' }, { status: 403 }));
        default:
          throw new Error(`Unexpected request: ${url.pathname}`);
      }
    };
    vi.stubGlobal('fetch', calls.mockImplementation(fetchDm));
    window.sessionStorage.setItem('conch.web.token', 'conch_member_secret');
    try {
      expect((await restore()).ok).toBe(true);
      vi.useFakeTimers();
      await act(async () => {
        render(<DmProvider api={dmApi} scope={scope} me={me}><DmInbox /><DmRoute conversationId={12} /></DmProvider>);
        await Promise.resolve();
      });
      if (kind === 'snapshot') {
        enabled = false;
        fireEvent.change(screen.getByRole('textbox', { name: 'Message to Grace' }), { target: { value: 'Hello' } });
        await act(async () => {
          fireEvent.click(screen.getByRole('button', { name: 'Send' }));
          await Promise.resolve();
        });
        expect(screen.queryByRole('textbox', { name: 'Message to Grace' })).toBeNull();
        await act(async () => { await vi.advanceTimersByTimeAsync(15_000); });
        expect(snapshots).toBe(2);
      }

      recovering = true;
      enabled = true;
      // Inbox refreshes already queued by focus should run when the deadline
      // expires, even before the next interval tick.
      fireEvent.focus(window);
      await act(async () => { await vi.advanceTimersByTimeAsync(kind === 'snapshot' || kind === 'list' ? 10_000 : 15_000); });

      if (kind === 'list') expect(screen.getByRole('button', { name: /^Grace/ })).toBeDefined();
      if (kind === 'history') expect(screen.getByRole('log', { name: 'Messages' })).toBeDefined();
      if (kind === 'read mark') {
        const readCalls = calls.mock.calls.filter(([path]) => path === '/v1/dms/12/read-state');
        expect(readCalls.map(([, init]) => init?.body)).toEqual(Array(2).fill(JSON.stringify({ last_read_id: mark.last_read_id })));
      }
      if (kind === 'snapshot') {
        expect(screen.getByRole('textbox', { name: 'Message to Grace' })).toBeDefined();
        expect(screen.getByText('Not sent: direct messages were off.')).toBeDefined();
        await act(async () => {
          stalled.resolve(Response.json({ ...snapshot(), dms_enabled: false }));
          await stalled.promise;
        });
        expect(screen.getByRole('textbox', { name: 'Message to Grace' })).toBeDefined();
      }
    } finally {
      cleanup();
      vi.useRealTimers();
      vi.unstubAllGlobals();
      window.sessionStorage.clear();
      await listChannels();
    }
  });

  it('edits and removes only the viewer’s own messages, and shows the server’s tombstone', async () => {
    const own = ownMessage();
    const gone = { ...own, revision: 8, removed: true, body: removedBody, file_ids: undefined };
    const changes = vi.fn(() => Promise.resolve({ ok: true as const, value: { messages: [gone] } }));
    const f = fake({ changes });
    mount(f);
    await ready();
    expect(screen.getAllByRole('button', { name: /^More actions for your message/ })).toHaveLength(1);
    fireEvent.click(screen.getByRole('button', { name: /^More actions for your message/ }));
    fireEvent.click(screen.getByRole('menuitem', { name: 'Edit' }));
    fireEvent.change(screen.getByRole('textbox', { name: 'Edit message' }), { target: { value: 'Sure. Draft attached.' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => { expect(f.api.edit).toHaveBeenCalledWith(12, 4305, 'Sure. Draft attached.'); });
    fireEvent.click(await screen.findByRole('button', { name: /^More actions for your message/ }));
    fireEvent.click(screen.getByRole('menuitem', { name: 'Remove' }));
    fireEvent.click(screen.getByRole('button', { name: 'Yes, remove' }));
    await waitFor(() => { expect(f.api.remove).toHaveBeenCalledWith(12, 4305); });
    await waitFor(() => { expect(screen.getByText(removedBody)).toBeDefined(); });
    expect(screen.queryByRole('button', { name: /^More actions for your message/ })).toBeNull();
  });

  it.each(['unchanged', 'same text in a newer revision'])('saves on the first try when the message text is %s', async (source) => {
    const f = fake();
    mount(f);
    await ready();
    beginEdit('my draft');
    if (source !== 'unchanged') receiveEdit(f, ownMessage().body);
    saveEdit();
    expect(f.api.edit).toHaveBeenCalledExactlyOnceWith(12, ownMessage().id, 'my draft');
    expect(screen.queryByText(editWarning)).toBeNull();
    await waitFor(() => { expect(screen.queryByRole('textbox', { name: 'Edit message' })).toBeNull(); });
  });

  it('does not warn or send when the draft matches the live edit', async () => {
    const f = fake();
    mount(f);
    await ready();
    beginEdit('my draft');
    receiveEdit(f, 'my draft');
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Save' }).disabled).toBe(true);
    saveEdit();
    expect(f.api.edit).not.toHaveBeenCalled();
    expect(screen.queryByText(editWarning)).toBeNull();
  });

  it('keeps the draft and focus, and only sends after a fresh Save', async () => {
    const clock = vi.spyOn(performance, 'now').mockReturnValue(1000);
    const f = fake();
    mount(f);
    await ready();
    const box = beginEdit('my draft');
    receiveEdit(f, 'from my other device');
    expect(document.activeElement).toBe(box);
    screen.getByRole('button', { name: 'Save' }).focus();
    saveEdit();
    expect(f.api.edit).not.toHaveBeenCalled();
    expect(editBox()).toBe(box);
    expect(box.value).toBe('my draft');
    expect(document.activeElement).toBe(box);
    expect(screen.getByText(editWarning).getAttribute('role')).toBe('status');
    const quote = screen.getByRole('region', { name: 'Newer message text' });
    expect(quote.textContent).toBe('from my other device');
    expect(quote.tabIndex).toBe(0);
    const save = screen.getByRole('button', { name: 'Save' });
    expect(screen.getByText(editWarning).nextElementSibling?.contains(save)).toBe(true);
    expect(fireEvent.keyDown(save, { key: ' ' })).toBe(false);
    saveEdit();
    expect(f.api.edit).not.toHaveBeenCalled();
    clock.mockReturnValue(1600);
    expect(fireEvent.keyDown(save, { key: 'Enter', repeat: true })).toBe(false);
    saveEdit();
    expect(f.api.edit).toHaveBeenCalledExactlyOnceWith(12, ownMessage().id, 'my draft');
    await waitFor(() => { expect(screen.queryByRole('textbox', { name: 'Edit message' })).toBeNull(); });
  });

  it.each(['changed', 'unchanged'] as const)('holds Save until the DM changes have been read again (%s message)', async (source) => {
    const beforeOpen = later<Awaited<ReturnType<DmApi['changes']>>>();
    const afterOpen = later<Awaited<ReturnType<DmApi['changes']>>>();
    const lastPage = later<Awaited<ReturnType<DmApi['changes']>>>();
    const changed = { ...ownMessage(), revision: 8, body: 'changed during the break' };
    const changes = vi.fn<DmApi['changes']>()
      .mockReturnValueOnce(beforeOpen.promise)
      .mockReturnValueOnce(afterOpen.promise)
      .mockReturnValueOnce(lastPage.promise);
    const f = fake({ changes });
    mount(f);
    await ready();
    const box = beginEdit('my draft');
    const save = screen.getByRole('button', { name: 'Save' });
    const reason = () => document.getElementById(save.getAttribute('aria-describedby') ?? '')?.textContent;
    act(() => {
      f.connection(false);
      f.frames({ type: 'lost' });
    });
    saveEdit();
    expect(f.api.edit).not.toHaveBeenCalled();
    expect(save.getAttribute('aria-disabled')).toBe('true');
    expect(reason()).toBe(editPausedText);

    act(() => { f.connection(true); });
    expect(reason()).toBe(editWaitsText);
    await act(async () => {
      beforeOpen.resolve({ ok: true, value: { messages: [] } });
      await beforeOpen.promise;
    });
    saveEdit();
    expect(f.api.edit).not.toHaveBeenCalled();
    expect(box.value).toBe('my draft');

    const other = { ...peerMessage(), revision: 7 };
    await act(async () => {
      afterOpen.resolve({ ok: true, value: { messages: [other], next_after: other.revision } });
      await afterOpen.promise;
    });
    expect(reason()).toBe(editWaitsText);
    await act(async () => {
      lastPage.resolve({ ok: true, value: { messages: source === 'changed' ? [changed] : [] } });
      await lastPage.promise;
    });
    expect(save.getAttribute('aria-disabled')).toBeNull();
    saveEdit();
    if (source === 'changed') {
      expect(f.api.edit).not.toHaveBeenCalled();
      expect(screen.getByText(changed.body)).toBeDefined();
    } else {
      expect(f.api.edit).toHaveBeenCalledExactlyOnceWith(12, ownMessage().id, 'my draft');
      await waitFor(() => { expect(screen.queryByRole('textbox', { name: 'Edit message' })).toBeNull(); });
    }
  });

  // Sending works without the person stream, and the polls bring what changed.
  // So an edit can be saved too, as long as what the page holds is that new.
  it.each(['lost', 'never there'])('saves an edit by the polls alone while the stream is %s', async (stream) => {
    const changes = vi.fn<DmApi['changes']>().mockResolvedValue({ ok: true, value: { messages: [] } });
    const f = fake({ changes });
    mount(stream === 'lost' ? f : { ...f, api: { ...f.api, live: (listener) => f.api.live(listener) } });
    await ready();
    beginEdit('my draft');
    const save = screen.getByRole('button', { name: 'Save' });
    const held = () => save.getAttribute('aria-disabled') === 'true';
    const poll = (answer: Awaited<ReturnType<DmApi['changes']>>) => act(async () => {
      changes.mockResolvedValueOnce(answer);
      f.frames({ type: 'poll' });
      await Promise.resolve();
    });
    if (stream === 'lost') act(() => { f.connection(false); });
    expect(held()).toBe(true);
    await poll({ ok: true, value: { messages: [] } });
    expect(held()).toBe(false);

    // A poll that fails, and a page that was hidden and so not polled.
    await poll({ ok: false, failure: 'network' });
    expect(held()).toBe(true);
    await poll({ ok: true, value: { messages: [] } });
    expect(held()).toBe(false);
    const back = later<Awaited<ReturnType<DmApi['changes']>>>();
    for (const state of ['hidden', 'visible']) {
      if (state === 'visible') changes.mockReturnValueOnce(back.promise);
      Object.defineProperty(document, 'visibilityState', { value: state, configurable: true });
      fireEvent(document, new Event('visibilitychange'));
      expect(held()).toBe(true);
    }
    await act(async () => {
      back.resolve({ ok: true, value: { messages: [] } });
      await back.promise;
    });
    expect(held()).toBe(false);
    saveEdit();
    expect(f.api.edit).toHaveBeenCalledExactlyOnceWith(12, ownMessage().id, 'my draft');
  });

  it.each(['hidden', 'shown again'])('does not count a poll from before the page was hidden that answers when it is %s', async (when) => {
    const old = later<Awaited<ReturnType<DmApi['changes']>>>();
    const back = later<Awaited<ReturnType<DmApi['changes']>>>();
    const changes = vi.fn<DmApi['changes']>().mockReturnValueOnce(old.promise).mockReturnValueOnce(back.promise);
    const f = fake({ changes });
    mount(f);
    await ready();
    beginEdit('my draft');
    const held = () => screen.getByRole('button', { name: 'Save' }).getAttribute('aria-disabled') === 'true';
    const turn = (state: string) => {
      Object.defineProperty(document, 'visibilityState', { value: state, configurable: true });
      fireEvent(document, new Event('visibilitychange'));
    };
    const answer = () => act(async () => {
      old.resolve({ ok: true, value: { messages: [] } });
      await old.promise;
    });
    act(() => {
      f.connection(false);
      f.frames({ type: 'poll' });
    });
    turn('hidden');
    if (when === 'hidden') await answer();
    turn('visible');
    if (when === 'shown again') await answer();
    expect(held()).toBe(true);
    saveEdit();
    expect(f.api.edit).not.toHaveBeenCalled();
    const newer = { ...ownMessage(), revision: 8, body: 'changed while the page was hidden' };
    await act(async () => {
      back.resolve({ ok: true, value: { messages: [newer] } });
      await back.promise;
    });
    expect(held()).toBe(false);
    saveEdit();
    expect(f.api.edit).not.toHaveBeenCalled();
    expect(screen.getByRole('region', { name: 'Newer message text' }).textContent).toBe(newer.body);
  });

  it('holds Save when the stream is back, until what the polls missed has been read', async () => {
    const poll = later<Awaited<ReturnType<DmApi['changes']>>>();
    const back = later<Awaited<ReturnType<DmApi['changes']>>>();
    const changes = vi.fn<DmApi['changes']>()
      .mockResolvedValueOnce({ ok: true, value: { messages: [] } })
      .mockReturnValueOnce(poll.promise)
      .mockReturnValueOnce(back.promise);
    const f = fake({ changes });
    mount(f);
    await ready();
    beginEdit('my draft');
    const save = screen.getByRole('button', { name: 'Save' });
    act(() => { f.connection(false); });
    await act(async () => {
      f.frames({ type: 'poll' });
      await Promise.resolve();
    });
    expect(save.getAttribute('aria-disabled')).toBeNull();

    // This poll was sent before the stream came back, and answers after.
    act(() => { f.frames({ type: 'poll' }); });
    act(() => { f.connection(true); });
    await act(async () => {
      poll.resolve({ ok: true, value: { messages: [] } });
      await poll.promise;
    });
    expect(save.getAttribute('aria-disabled')).toBe('true');
    saveEdit();
    expect(f.api.edit).not.toHaveBeenCalled();
    await act(async () => {
      back.resolve({ ok: true, value: { messages: [{ ...ownMessage(), revision: 8, body: 'from my other window' }] } });
      await back.promise;
    });
    expect(save.getAttribute('aria-disabled')).toBeNull();
    saveEdit();
    expect(f.api.edit).not.toHaveBeenCalled();
    expect(screen.getByText(editWarning)).toBeDefined();
  });

  it('rebases on its own edit after the DM save answer is lost', async () => {
    const edit = vi.fn<DmApi['edit']>()
      .mockResolvedValueOnce({ ok: false, failure: 'network' })
      .mockResolvedValueOnce({ ok: true, value: { ...ownMessage(), revision: 9, body: 'my next edit' } });
    const f = fake({ edit });
    mount(f);
    await ready();
    const box = beginEdit('my first edit');
    saveEdit();
    await screen.findByRole('alert');
    receiveEdit(f, 'my first edit');
    fireEvent.change(box, { target: { value: 'my next edit' } });
    saveEdit();
    expect(edit).toHaveBeenCalledTimes(2);
    expect(edit).toHaveBeenLastCalledWith(12, ownMessage().id, 'my next edit');
    await waitFor(() => { expect(screen.queryByRole('textbox', { name: 'Edit message' })).toBeNull(); });
  });

  it('checks again if another version arrives before the second Save', async () => {
    const f = fake();
    mount(f);
    await ready();
    beginEdit('my draft');
    receiveEdit(f, 'from my other device');
    saveEdit();
    receiveEdit(f, 'an even newer version', 9);
    saveEdit();
    expect(f.api.edit).not.toHaveBeenCalled();
    expect(screen.getByText(editWarning).getAttribute('role')).toBe('status');
    expect(screen.getByText('an even newer version')).toBeDefined();
  });

  it('keeps the newer version when the writer cancels after the first Save', async () => {
    const f = fake();
    mount(f);
    await ready();
    beginEdit('my draft');
    receiveEdit(f, 'from my other device');
    saveEdit();
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(f.api.edit).not.toHaveBeenCalled();
    expect(screen.queryByRole('textbox', { name: 'Edit message' })).toBeNull();
    expect(screen.queryByText(editWarning)).toBeNull();
    expect(screen.getByText('from my other device')).toBeDefined();
  });

  it('hides the editor and focuses the tombstone row when the message is removed during the edit', async () => {
    const f = fake();
    mount(f);
    await ready();
    beginEdit('my draft');
    const message = { ...ownMessage(), revision: 8, removed: true, body: removedBody, file_ids: undefined };
    act(() => { f.frames({ type: 'removed', frame: { schema: 'conch.dm_message_removed.v1', message } }); });
    expect(screen.queryByRole('textbox', { name: 'Edit message' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull();
    expect(document.activeElement).toBe(screen.getByText(removedBody).closest('li'));
    expect(f.api.edit).not.toHaveBeenCalled();
  });

  it('shows the tombstone the server holds when the conversation is read again after a reconnect', async () => {
    const history = { order: 'desc' as const, messages: [removedMessage(), peerMessage()].sort((a, b) => b.id - a.id) };
    const f = fake({ history: vi.fn(() => Promise.resolve({ ok: true as const, value: history })) });
    mount(f);
    await ready();
    expect(screen.getByText(removedBody)).toBeDefined();
  });

  it('applies a polled edit and replaces a removed message on an earlier loaded page', async () => {
    const earlier = { ...peerMessage(), id: 4300, revision: 3, body: 'An earlier message' };
    const removed = { ...earlier, revision: 7, removed: true, body: removedBody };
    const edited = { ...peerMessage(), revision: 8, body: 'An edited reply' };
    const latest = { order: 'desc' as const, messages: [peerMessage()], next_before: 4310 };
    const history = vi.fn<DmApi['history']>()
      .mockResolvedValueOnce({ ok: true, value: latest })
      .mockResolvedValueOnce({ ok: true, value: { order: 'desc', messages: [earlier] } })
      .mockResolvedValue({ ok: true, value: { ...latest, messages: [edited] } });
    const changes = vi.fn<DmApi['changes']>().mockResolvedValue({ ok: true, value: { messages: [removed, edited] } });
    const f = fake({ history, changes });
    mount(f);
    const log = await ready();
    fireEvent.click(screen.getByRole('button', { name: 'Load earlier messages' }));
    await screen.findByText(earlier.body);
    await act(async () => {
      f.frames({ type: 'poll' });
      await Promise.resolve();
    });
    expect(screen.getByRole('log', { name: 'Messages' })).toBe(log);
    await waitFor(() => { expect(bodies()).toEqual([removedBody, edited.body]); });
    expect(changes).toHaveBeenCalledExactlyOnceWith(12, 6);
    expect(history).toHaveBeenCalledTimes(2);
    expect(screen.queryByRole('button', { name: 'Load earlier messages' })).toBeNull();
  });

  it('catches all 51 replies received in the background and can still load earlier history', async () => {
    const initial = fixture<ListDMMessagesResponseV1>('list-dm-messages-response-v1');
    const initialBodies = [...initial.messages].reverse().map((message) => message.body);
    const earlier = { ...peerMessage(), id: 4300, revision: 3, body: 'Earlier history' };
    const replies = Array.from({ length: 51 }, (_, i) => ({ ...peerMessage(), id: 4311 + i, revision: 7 + i, body: `Reply ${String(i + 1)}` }));
    const newestPage = replies.slice(-50).reverse();
    let inBackground = false;
    const history = vi.fn<DmApi['history']>().mockImplementation((_id, { before }) => Promise.resolve({
      ok: true,
      value: before !== undefined
        ? { order: 'desc', messages: [earlier] }
        : inBackground ? { order: 'desc', messages: newestPage, next_before: newestPage.at(-1)?.id } : initial,
    }));
    const changes = vi.fn<DmApi['changes']>()
      .mockResolvedValueOnce({ ok: true, value: { messages: replies.slice(0, 50), next_after: 56 } })
      .mockResolvedValueOnce({ ok: true, value: { messages: replies.slice(50) } });
    const f = fake({ history, changes });
    mount(f);
    await ready();
    Object.defineProperty(document, 'visibilityState', { value: 'hidden', configurable: true });
    fireEvent(document, new Event('visibilitychange'));
    inBackground = true;
    Object.defineProperty(document, 'visibilityState', { value: 'visible', configurable: true });
    await act(async () => {
      fireEvent(document, new Event('visibilitychange'));
      await Promise.resolve();
    });
    const caughtUp = [...initialBodies, ...replies.map((reply) => reply.body)];
    await waitFor(() => { expect(bodies()).toEqual(caughtUp); });
    expect(changes.mock.calls).toEqual([[12, 6], [12, 56]]);
    expect(history).toHaveBeenCalledExactlyOnceWith(12, { order: 'desc' });
    fireEvent.click(screen.getByRole('button', { name: 'Load earlier messages' }));
    await screen.findByText(earlier.body);
    expect(history).toHaveBeenLastCalledWith(12, { order: 'desc', before: 4305 });
    expect(bodies()).toEqual([earlier.body, ...caughtUp]);
    expect(screen.queryByRole('button', { name: 'Load earlier messages' })).toBeNull();
  });

  it.each([
    ['Search', () => screen.queryByRole('button', { name: 'Search' })],
    ['Attach', () => screen.queryByRole('button', { name: 'Attach' })],
    ['Download', () => screen.queryByRole('button', { name: 'Download draft.pdf' })],
  ] as const)('hides %s while its route is unserved', async (_label, query) => {
    // The file (#2023) and search (#2024) routes are served; a server
    // without them is simulated.
    mockOperationAvailability({ uploadDmFile: false, dmFileMeta: false, dmFileBytes: false, searchDmMessages: false });
    mount(fake());
    await ready();
    expect(screen.getByRole('textbox', { name: 'Message to Grace' })).toBeDefined();
    expect(query()).toBeNull();
  });

  it('offers attaching and downloading once the file routes are served', async () => {
    mount(fake());
    await ready();
    expect(screen.getByRole('button', { name: 'Attach' })).toBeDefined();
    expect(await screen.findByRole('button', { name: 'Download draft.pdf' })).toBeDefined();
  });

  it('marks the newest message read, once', async () => {
    const f = fake();
    mount(f);
    await ready();
    await waitFor(() => { expect(f.api.markRead).toHaveBeenCalledWith(12, 4310); });
    expect(f.api.markRead).toHaveBeenCalledTimes(1);
  });

  it('reads files and searches through the conversation’s own endpoints', async () => {
    const f = fake();
    mount(f);
    await ready();
    expect(await screen.findByRole('button', { name: 'Download draft.pdf' })).toBeDefined();
    expect(f.api.fileMeta).toHaveBeenCalledWith(12, 41);
    fireEvent.click(screen.getByRole('button', { name: 'Search' }));
    fireEvent.change(screen.getByRole('searchbox', { name: 'Search this conversation' }), { target: { value: 'draft' } });
    fireEvent.click(within(screen.getByRole('search')).getByRole('button', { name: 'Search' }));
    expect(await screen.findByRole('list', { name: 'Search results' })).toBeDefined();
    expect(f.api.search).toHaveBeenCalledWith(12, 'draft', undefined);
  });

  it('opens the picker from Attach and sends the uploaded file by its id', async () => {
    mockOperationAvailability({ uploadDmFile: true });
    const f = fake();
    mount(f);
    await ready();
    const input = screen.getByLabelText('Attach a file');
    const openPicker = vi.spyOn(input, 'click');
    fireEvent.click(screen.getByRole('button', { name: 'Attach' }));
    expect(openPicker).toHaveBeenCalledOnce();
    fireEvent.change(input, { target: { files: [new File(['x'], 'draft.pdf', { type: 'application/pdf' })] } });
    await screen.findByRole('list', { name: 'Attached files' });
    expect(f.api.uploadFile).toHaveBeenCalledWith(12, 'draft.pdf', 'application/pdf', expect.any(File), expect.any(AbortSignal));
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    await waitFor(() => { expect(f.api.send).toHaveBeenCalled(); });
    expect(vi.mocked(f.api.send).mock.calls[0]?.[1].file_ids).toEqual([41]);
  });

  it('says it is no longer available when the server answers not found, with no composer', async () => {
    const f = fake({ get: vi.fn(() => Promise.resolve({ ok: false as const, failure: 'not_found' as const })), history: vi.fn(() => Promise.resolve({ ok: false as const, failure: 'not_found' as const })) });
    mount(f);
    expect((await screen.findByRole('alert')).textContent).toContain('no longer available');
    expect(screen.queryByRole('textbox')).toBeNull();
  });

  it('clears displayed history and composer when a refresh loses authorization', async () => {
    const changes = vi.fn<DmApi['changes']>().mockResolvedValue({ ok: false, failure: 'unauthorized' });
    const f = fake({ changes });
    mount(f);
    await ready();
    act(() => { f.frames({ type: 'poll' }); });
    expect((await screen.findByRole('alert')).textContent).toContain('no longer available');
    expect(screen.queryByRole('log')).toBeNull();
    expect(screen.queryByRole('textbox')).toBeNull();
  });

  it('offers Try again when the load fails', async () => {
    const history = vi.fn()
      .mockResolvedValueOnce({ ok: false, failure: 'network' })
      .mockResolvedValue({ ok: true, value: fixture('list-dm-messages-response-v1') });
    const f = fake({ history: history as unknown as DmApi['history'] });
    mount(f);
    fireEvent.click(await screen.findByRole('button', { name: 'Try again' }));
    await ready();
    expect(bodies()).toHaveLength(2);
  });

  it('drops an answer that arrives after switching conversations', async () => {
    const slow = later<{ ok: true; value: unknown }>();
    const other = { ...conversation(), id: 14, peer_id: 9, peer_name: 'Linus' };
    const f = fake({
      get: vi.fn((id: number) => (id === 12 ? slow.promise : Promise.resolve({ ok: true as const, value: other }))) as unknown as DmApi['get'],
      history: vi.fn((id: number) => (id === 12 ? slow.promise : Promise.resolve({ ok: true as const, value: { order: 'desc' as const, messages: [] } }))) as unknown as DmApi['history'],
    });
    const { show } = mount(f, 12);
    show(14);
    expect(await screen.findByRole('heading', { name: 'Linus' })).toBeDefined();
    await act(async () => {
      slow.resolve({ ok: true, value: { ...conversation(), messages: [peerMessage()], order: 'desc' } });
      await slow.promise;
    });
    expect(screen.getByRole('heading', { name: 'Linus' })).toBeDefined();
    expect(screen.queryByText('Got a minute after standup?')).toBeNull();
    expect(f.api.markRead).not.toHaveBeenCalledWith(12, expect.anything());
  });

  it('shows nothing of the old account when the scope changes under the same conversation id', async () => {
    const f = fake();
    const { show } = mount(f, 12, '', 'https://a.example|3');
    await ready();
    expect(bodies()).toHaveLength(2);
    const slow = later<never>();
    vi.mocked(f.api.history).mockReturnValue(slow.promise);
    vi.mocked(f.api.get).mockReturnValue(slow.promise);
    show(12, 'https://b.example|3');
    expect(screen.queryByText('Thanks, reading it now.')).toBeNull();
    expect(screen.getByText('Loading conversation…')).toBeDefined();
  });

  it('catches up with the changes route when a frame skips a revision', async () => {
    const missed = { ...peerMessage(), id: 4312, revision: 9, body: 'missed one' };
    const f = fake({ changes: vi.fn(() => Promise.resolve({ ok: true as const, value: { messages: [missed] } })) });
    mount(f);
    await ready();
    act(() => { f.frames({ type: 'message', message: { ...peerMessage(), id: 4313, revision: 10, body: 'live one' } }); });
    await waitFor(() => { expect(bodies()).toContain('missed one'); });
    expect(f.api.changes).toHaveBeenCalledWith(12, 6);
    expect(bodies().slice(-2)).toEqual(['missed one', 'live one']);
  });

  it('recovers a missed removal after a higher send response and a failed changes request', async () => {
    const removal = { ...ownMessage(), revision: 7, removed: true, body: removedBody, file_ids: undefined };
    const changes = vi.fn<DmApi['changes']>()
      .mockResolvedValueOnce({ ok: false, failure: 'network' })
      .mockResolvedValueOnce({ ok: true, value: { messages: [removal] } });
    const f = fake({
      changes,
      send: vi.fn<DmApi['send']>().mockResolvedValue({ ok: true, message: { ...ownMessage(), id: 4311, revision: 8, body: 'new message' } }),
    });
    mount(f);
    await ready();
    fireEvent.change(screen.getByRole('textbox', { name: 'Message to Grace' }), { target: { value: 'new message' } });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    await screen.findByText('new message');
    await act(async () => {
      f.frames({ type: 'poll' });
      await Promise.resolve();
    });
    expect(changes.mock.calls).toEqual([[12, 6], [12, 6]]);
    expect(await screen.findByText(removedBody)).toBeDefined();
  });

  it('retries a failed live gap from the same revision', async () => {
    const missed = { ...peerMessage(), id: 4312, revision: 7, body: 'missed one' };
    const changes = vi.fn<DmApi['changes']>()
      .mockResolvedValueOnce({ ok: false, failure: 'network' })
      .mockResolvedValueOnce({ ok: true, value: { messages: [missed] } });
    const f = fake({ changes });
    mount(f);
    await ready();
    await act(async () => {
      f.frames({ type: 'message', message: { ...peerMessage(), id: 4313, revision: 8, body: 'live one' } });
      await Promise.resolve();
    });
    await act(async () => {
      f.frames({ type: 'poll' });
      await Promise.resolve();
    });
    expect(changes.mock.calls).toEqual([[12, 6], [12, 6]]);
    expect(bodies().slice(-2)).toEqual(['missed one', 'live one']);
  });

  it.each(['headers', 'body'])('times out stalled browser changes %s and catches up from the same revision', async (stall) => {
    const reply = { ...peerMessage(), id: 4311, revision: 7, body: 'After reconnecting' };
    const changes = vi.fn<typeof fetch>()
      .mockImplementationOnce(() => stall === 'body'
        ? Promise.resolve(new Response(new ReadableStream(), { status: 403 }))
        : later<Response>().promise)
      .mockResolvedValueOnce(Response.json({ messages: [reply] }))
      .mockImplementation(() => Promise.resolve(Response.json({ messages: [] })));
    vi.stubGlobal('fetch', vi.fn<typeof fetch>((path, init) => {
      if (path === '/v1/whoami') return Promise.resolve(Response.json({ id: me, kind: 'human', name: 'Ada', role: 'member' }));
      if (typeof path === 'string' && path.startsWith('/v1/dms/12/changes?')) return changes(path, init);
      throw new Error('Unexpected request');
    }));
    window.sessionStorage.setItem('conch.web.token', 'conch_member_secret');
    try {
      expect((await restore()).ok).toBe(true);
      vi.useFakeTimers();
      await act(async () => {
        mount(fake({ changes: dmApi.changes, live: dmApi.live }));
        await Promise.resolve();
      });
      expect(screen.getByRole('log', { name: 'Messages' })).toBeDefined();

      await act(async () => { await vi.advanceTimersByTimeAsync(15_000); });
      expect(changes).toHaveBeenCalledTimes(1);
      if (stall === 'body') {
        // The queued focus refresh can take over as soon as the deadline expires.
        fireEvent.focus(window);
        expect(changes).toHaveBeenCalledTimes(1);
      }
      await act(async () => { await vi.advanceTimersByTimeAsync(stall === 'body' ? 10_000 : 15_000); });
      // The failed read is also retried by itself (5 s), with no stream poll to do it.
      expect(changes.mock.calls.map(([path]) => path).slice(0, 2)).toEqual([
        '/v1/dms/12/changes?after=6', '/v1/dms/12/changes?after=6',
      ]);
      expect(changes.mock.calls[0]?.[1]?.signal?.aborted).toBe(true);
      expect(bodies()).toContain(reply.body);

      await act(async () => {
        fireEvent.focus(window);
        await Promise.resolve();
      });
      expect(changes.mock.calls[2]?.[0]).toBe('/v1/dms/12/changes?after=7');
    } finally {
      cleanup();
      vi.useRealTimers();
      vi.unstubAllGlobals();
      window.sessionStorage.clear();
      await listChannels();
    }
  });

  it('ignores a frame for another conversation', async () => {
    const f = fake();
    mount(f);
    await ready();
    act(() => { f.frames({ type: 'message', message: { ...peerMessage(), conversation_id: 99, id: 1, revision: 7, body: 'elsewhere' } }); });
    expect(bodies()).not.toContain('elsewhere');
  });
});

// Issue #2881: a pending missed-call entry ends only at a read mark, so
// seeing the conversation sends one even with no newer message to mark.
describe('the transcript with a missed call', () => {
  const entry = 'call:c-1:2';
  // A conversation with no message yet, as the server gives it, under id 12.
  const emptyFake = (over: Partial<DmApi> = {}) => fake({
    get: vi.fn<DmApi['get']>().mockResolvedValue({ ok: true, value: { ...fixture<DMConversationV1>('dm-conversation-v1-new'), id: 12 } }),
    history: vi.fn<DmApi['history']>().mockResolvedValue({ ok: true, value: fixture<ListDMMessagesResponseV1>('list-dm-messages-response-v1-empty') }),
    ...over,
  });
  const open = (f: Fake, missedCall: string | null, viewing = true) => {
    const onMissedCallRead = vi.fn<(entry: string) => void>();
    const onRead = vi.fn<(state: DMReadStateV1) => void>();
    const result = render(<DmTranscript conversationId={12} api={f.api} scope={scope} viewer={me} draft="" onDraft={() => undefined} onRead={onRead} viewing={viewing} missedCall={missedCall} onMissedCallRead={onMissedCallRead} />);
    return { ...result, onMissedCallRead, onRead };
  };
  const settle = () => act(() => new Promise<void>((resolve) => { setTimeout(resolve, 20); }));

  beforeEach(() => {
    vi.spyOn(document, 'hasFocus').mockReturnValue(true);
  });

  it('sends one mark at 0 for an empty conversation, and none when it is opened again with nothing pending', async () => {
    const f = emptyFake();
    const first = open(f, entry);
    await waitFor(() => { expect(first.onMissedCallRead).toHaveBeenCalledWith(entry); });
    await settle();
    expect(f.api.markRead).toHaveBeenCalledTimes(1);
    expect(f.api.markRead).toHaveBeenCalledWith(12, 0);
    first.unmount();

    open(f, null);
    await waitFor(() => { expect(f.api.history).toHaveBeenCalledTimes(2); });
    await settle();
    expect(f.api.markRead).toHaveBeenCalledTimes(1);
  });

  it('marks at the current read mark when every message is already read, so the mark does not move', async () => {
    const f = fake({ get: vi.fn<DmApi['get']>().mockResolvedValue({ ok: true, value: { ...conversation(), last_read_id: 4310, unread: 0 } }) });
    const { onMissedCallRead, onRead } = open(f, entry);
    await waitFor(() => { expect(onMissedCallRead).toHaveBeenCalledWith(entry); });
    await settle();
    expect(vi.mocked(f.api.markRead).mock.calls).toEqual([[12, 4310]]);
    expect(onRead.mock.calls.map(([state]) => [state.last_read_id, state.unread])).toEqual([[4310, 0]]);
  });

  it('sends only the newest message’s mark when there is one, which ends the entry too', async () => {
    const f = fake();
    const { onMissedCallRead } = open(f, entry);
    await waitFor(() => { expect(onMissedCallRead).toHaveBeenCalledWith(entry); });
    await settle();
    expect(vi.mocked(f.api.markRead).mock.calls).toEqual([[12, 4310]]);
  });

  it('sends none while the window is unfocused, and one once it is focused', async () => {
    const focus = vi.spyOn(document, 'hasFocus').mockReturnValue(false);
    const f = emptyFake();
    const { onMissedCallRead } = open(f, entry);
    await waitFor(() => { expect(f.api.history).toHaveBeenCalled(); });
    await settle();
    expect(f.api.markRead).not.toHaveBeenCalled();
    focus.mockReturnValue(true);
    act(() => { window.dispatchEvent(new Event('focus')); });
    await waitFor(() => { expect(onMissedCallRead).toHaveBeenCalledWith(entry); });
    expect(vi.mocked(f.api.markRead).mock.calls).toEqual([[12, 0]]);
  });

  it('sends none while the page is hidden', async () => {
    Object.defineProperty(document, 'visibilityState', { value: 'hidden', configurable: true });
    const f = emptyFake();
    open(f, entry);
    await waitFor(() => { expect(f.api.history).toHaveBeenCalled(); });
    await settle();
    expect(f.api.markRead).not.toHaveBeenCalled();
  });

  it('sends none while another view covers the conversation', async () => {
    const f = emptyFake();
    open(f, entry, false);
    await waitFor(() => { expect(f.api.history).toHaveBeenCalled(); });
    await settle();
    expect(f.api.markRead).not.toHaveBeenCalled();
  });

  it('retries a transient failure of the mark after a poll, and sends none once it is acknowledged', async () => {
    const markRead = vi.fn<DmApi['markRead']>()
      .mockResolvedValueOnce({ ok: false, failure: 'network' })
      .mockResolvedValue({ ok: true, value: { ...fixture<DMReadStateV1>('dm-read-state-v1'), conversation_id: 12, last_read_id: 0, unread: 0 } });
    const f = emptyFake({ markRead });
    const { onMissedCallRead } = open(f, entry);
    await waitFor(() => { expect(markRead.mock.calls).toEqual([[12, 0]]); });
    await settle();
    expect(onMissedCallRead).not.toHaveBeenCalled();
    act(() => { f.frames({ type: 'poll' }); });
    await waitFor(() => { expect(onMissedCallRead).toHaveBeenCalledWith(entry); });
    act(() => { f.frames({ type: 'poll' }); });
    await settle();
    expect(markRead.mock.calls).toEqual([[12, 0], [12, 0]]);
  });

  it('sends no second mark when the window loses and regains focus after the mark', async () => {
    const focus = vi.spyOn(document, 'hasFocus').mockReturnValue(true);
    const f = emptyFake();
    const { onMissedCallRead } = open(f, entry);
    await waitFor(() => { expect(onMissedCallRead).toHaveBeenCalledWith(entry); });
    focus.mockReturnValue(false);
    act(() => { window.dispatchEvent(new Event('blur')); });
    focus.mockReturnValue(true);
    act(() => { window.dispatchEvent(new Event('focus')); });
    await settle();
    expect(vi.mocked(f.api.markRead).mock.calls).toEqual([[12, 0]]);
    expect(onMissedCallRead).toHaveBeenCalledTimes(1);
  });

  it('gets its entry from the route and says there which entry the mark ended', async () => {
    const calls: PrivateCallAPI = { subscribe: vi.fn(), history: vi.fn().mockResolvedValue({ calls: [] }), invite: vi.fn(), action: vi.fn() };
    const f = emptyFake();
    const marked = vi.fn<(conversation: number, entry: string) => void>();
    render(
      <PrivateCallProvider scope={{ origin: 'https://a.example', account: me }} options={{ api: calls }} channelVoice={{ isBusy: () => false, leave: () => Promise.resolve() }}>
        <DmProvider api={f.api} scope={scope} me={me}>
          <DmMissedCalls.Provider value={{ pending: new Map([[12, entry]]), marked }}>
            <DmRoute conversationId={12} />
          </DmMissedCalls.Provider>
        </DmProvider>
      </PrivateCallProvider>,
    );
    await waitFor(() => { expect(marked).toHaveBeenCalledWith(12, entry); });
    await settle();
    expect(vi.mocked(f.api.markRead).mock.calls).toEqual([[12, 0]]);
  });
});

// Issue #3941: an enlarged picture is a small box over a backdrop too dark to
// read through, and the newest message is behind it.
describe('the transcript under a dialog', () => {
  it.each([
    ['waits for a backdrop too dark to read through to go', 0.75, 0],
    ['reads on under one that leaves the messages readable', 0.55, 1],
  ])('%s', async (_name, alpha, marks) => {
    vi.stubGlobal('IntersectionObserver', class { observe() {} unobserve() {} disconnect() {} });
    const bounds = vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
      if (this.classList.contains('test-backdrop')) return new DOMRect(0, 0, 800, 800);
      return this.getAttribute('role') === 'log' || this.matches('li[data-message]') ? new DOMRect(0, 100, 800, 600) : new DOMRect();
    });
    const backdrop = document.createElement('div');
    backdrop.className = 'test-backdrop';
    backdrop.style.cssText = `position: fixed; background-color: rgba(0, 0, 0, ${String(alpha)})`;
    const dialog = document.createElement('div');
    dialog.setAttribute('aria-modal', 'true');
    document.body.append(backdrop, dialog);
    try {
      const f = fake();
      mount(f);
      await ready();
      await act(() => new Promise<void>((resolve) => { setTimeout(resolve, 20); }));
      expect(f.api.markRead).toHaveBeenCalledTimes(marks);
      await act(async () => {
        backdrop.remove();
        dialog.remove();
        await Promise.resolve();
      });
      await waitFor(() => { expect(f.api.markRead).toHaveBeenCalledTimes(1); });
    } finally {
      backdrop.remove();
      dialog.remove();
      bounds.mockRestore();
    }
  });
});
