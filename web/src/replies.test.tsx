import { cloneElement } from 'react';
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import * as api from './api';
import { BlocksProvider, type Blocks } from './blocks';
import { heldOverText, heldText } from './Composer';
import { clock, Conversation } from './Conversation';
import { ModerationScope } from './Moderation';
import { replyPausedText, replyWaitsText } from './ReplyBox';
import { forgetFileNames, rememberFileName } from './spoilerFiles';
import type { Audience, MessageV2 } from './schema/message';
import type { ChannelChat, PendingSend } from './state/messages';

const at = '2026-10-26T00:00:00Z';
const root = (audience?: Audience): MessageV2 => ({ schema: 'conch.message.v2', id: 1, channel_id: 7, author_id: 3, created_at: at, body: 'root', ...(audience === undefined ? {} : { audience }) });
const reply = (id: number, body = `reply ${String(id)}`): MessageV2 => ({ schema: 'conch.message.v2', id, channel_id: 7, author_id: 3, created_at: at, body, thread_root_id: 1 });
const people = new Map([[2, { name: 'ada', kind: 'human' as const }], [3, { name: 'bea', kind: 'human' as const }]]);
// Controls are named by author and time, never by id (issue #1040).
const who = `bea's message, ${clock(at)}`;
const openName = `Open thread for ${who}`;
const threadName = `Thread around ${who}`;
const menuName = `More actions for ${who}`;

function messageRow(id: number) {
  const row = screen.getByRole('log', { name: 'Messages' }).querySelector<HTMLElement>(`:scope > .messages > [data-message-id="${String(id)}"]`);
  if (row === null) throw new Error(`Missing message ${String(id)}`);
  return within(row);
}

function openReply() {
  const row = messageRow(1);
  const button = row.getByRole('button', { name: menuName });
  fireEvent.click(button);
  fireEvent.click(row.getByRole('menuitem', { name: 'Reply' }));
  return button;
}

function chat(messages: readonly MessageV2[], pending: readonly PendingSend[] = []): ChannelChat {
  return { byId: new Map(messages.map((message) => [message.id, message])), pending, sentIds: new Set(), history: 'ready', older: 'idle', exhausted: true, trimmed: false, dropped: 0, nextLocalId: 3, edits: new Map(), final: new Set() };
}

function conversation(messages: readonly MessageV2[], pending: readonly PendingSend[] = [], onReplySend = vi.fn(), live: 'open' | 'reconnecting' = 'open', channelId?: number) {
  return (
    <Conversation
      channelId={channelId}
      channel="general"
      chat={chat(messages, pending)}
      live={live}
      people={people}
      nets={new Map([[4, 'blue']])}
      viewer={2}
      draft="channel draft"
      target={{ net: null, whisper: null, refusal: null, note: null }}
      monitored={new Set()}
      onDraft={() => undefined}
      onTarget={() => undefined}
      onSend={() => undefined}
      onReplySend={onReplySend}
      onRetrySend={() => undefined}
      onDismissSend={() => undefined}
      onLoadOlder={() => undefined}
      onReload={() => undefined}
      onBottom={() => undefined}
    />
  );
}

function view(messages: readonly MessageV2[], pending: readonly PendingSend[] = [], onReplySend = vi.fn(), live: 'open' | 'reconnecting' = 'open', channelId?: number) {
  return render(conversation(messages, pending, onReplySend, live, channelId));
}

function phoneViewport(initial = true) {
  const query = Object.assign(new EventTarget(), { matches: initial });
  vi.stubGlobal('matchMedia', () => query);
  return (matches: boolean) => {
    act(() => {
      query.matches = matches;
      query.dispatchEvent(new Event('change'));
    });
  };
}

function blocks(...ids: number[]): Blocks {
  return { blocked: new Set(ids), list: [], loaded: true, block: vi.fn(() => Promise.resolve(true)), unblock: vi.fn(() => Promise.resolve(true)), signal: vi.fn() };
}

beforeEach(() => {
  HTMLElement.prototype.scrollIntoView = vi.fn();
});

afterEach(() => {
  window.sessionStorage.clear();
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe('one-level replies', () => {
  it('moves Sent from an open thread to the newest own message and keeps Failed', async () => {
    const acknowledgedReply = { ...reply(2), author_id: 2 };
    const laterPost = { ...root(), id: 3, author_id: 2, body: 'later post' };
    const failed: PendingSend = { localId: 2, channelId: 7, authorId: 2, body: 'failed reply', at: 1, status: 'failed', phase: 'failed', attachments: [], reconcileAfter: 0, threadRootId: 1 };
    const initial = [root(), acknowledgedReply];
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: initial } });
    const { rerender } = render(cloneElement(conversation(initial, [failed]), {
      chat: { ...chat(initial, [failed]), sentIds: new Set([2]) },
    }));
    openReply();
    const thread = await screen.findByRole('region', { name: threadName });
    await within(thread).findByText('Sent');
    expect(screen.getAllByText('Sent')).toHaveLength(1);

    const updated = [...initial, laterPost];
    rerender(cloneElement(conversation(updated, [failed]), {
      chat: { ...chat(updated, [failed]), sentIds: new Set([2, 3]) },
    }));
    expect(messageRow(3).getByText('Sent')).toBeTruthy();
    expect(within(thread).queryByText('Sent')).toBeNull();
    expect(within(thread).getByText('Failed')).toBeTruthy();
  });

  it('opens root and replies, preserves audience, sends by keyboard, and restores focus', async () => {
    const audience = { kind: 'net', net_id: 4 } as const;
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(audience), reply(2)] } });
    const onReplySend = vi.fn();
    view([root(audience)], [], onReplySend);
    const opener = openReply();
    const thread = await screen.findByRole('region', { name: threadName });
    expect(within(thread).getByText('root')).toBeTruthy();
    expect(within(thread).getByText('reply 2')).toBeTruthy();
    expect(within(thread).getByText('→ net blue;').closest('p')?.textContent).toBe('Replying to → net blue; the audience cannot be changed.');
    expect(within(thread).queryByRole('menuitem', { name: 'Reply' })).toBeNull();
    expect(within(thread).queryByText('To:')).toBeNull();
    const composer = within(thread).getByRole('textbox', { name: 'Reply to bea' });
    const heading = within(thread).getByRole('heading', { name: 'Thread' });
    expect(document.activeElement).toBe(heading);
    fireEvent.click(opener);
    fireEvent.click(messageRow(1).getByRole('menuitem', { name: /^Reply$/ }));
    expect(document.activeElement).toBe(heading);
    composer.focus();
    fireEvent.change(composer, { target: { value: 'answer' } });
    fireEvent.keyDown(composer, { key: 'Enter' });
    expect(onReplySend).toHaveBeenCalledWith('answer', 1, audience);
    expect(screen.getByRole('textbox', { name: 'Message #general (outside the thread)' })).toHaveProperty('value', 'channel draft');
    fireEvent.click(within(thread).getByRole('button', { name: 'Close thread' }));
    expect(document.activeElement).toBe(opener);
  });

  it('gives the reply box the composer’s formatting and emoji, and no Attach (issue #3123)', async () => {
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2)] } });
    view([root()]);
    openReply();
    const thread = await screen.findByRole('region', { name: threadName });
    const box = within(thread).getByRole<HTMLTextAreaElement>('textbox', { name: 'Reply to bea' });
    fireEvent.change(box, { target: { value: 'hello' } });
    box.setSelectionRange(0, 5);
    expect(within(thread).getByRole('toolbar', { name: 'Reply formatting' })).toBeTruthy();
    fireEvent.click(within(thread).getByRole('button', { name: 'Bold' }));
    expect(box.value).toBe('**hello**');
    expect(within(thread).getByRole('button', { name: 'Add emoji to reply' })).toBeTruthy();
    expect(within(thread).queryByRole('button', { name: 'Attach' })).toBeNull();
  });

  it('deduplicates live replies and pages with next_after', async () => {
    const load = vi.spyOn(api, 'loadThread')
      .mockResolvedValueOnce({ ok: true, value: { messages: [root(), reply(2)], next_after: 2 } })
      .mockResolvedValueOnce({ ok: true, value: { messages: [reply(2), reply(3)] } });
    view([root(), reply(3)]);
    fireEvent.click(screen.getByRole('button', { name: openName }));
    const thread = await screen.findByRole('region', { name: threadName });
    expect(within(thread).getAllByRole('listitem')).toHaveLength(3);
    fireEvent.click(within(thread).getByRole('button', { name: 'Load more replies' }));
    await waitFor(() => {
      expect(within(thread).getAllByRole('listitem')).toHaveLength(3);
    });
    expect(load).toHaveBeenLastCalledWith('general', 1, 2);
    expect(within(thread).getAllByText('reply 3')).toHaveLength(1);
  });

  it('keeps reply pending rows inside the thread and disables sending on reconnect', async () => {
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root()] } });
    const pending: PendingSend = { localId: 2, channelId: 7, authorId: 2, body: 'pending reply', at: 1, status: 'failed', phase: 'failed', attachments: [], reconcileAfter: 0, threadRootId: 1 };
    view([root()], [pending], vi.fn(), 'reconnecting');
    expect(screen.queryByText('pending reply')).toBeNull();
    openReply();
    const thread = await screen.findByRole('region', { name: threadName });
    expect(within(thread).getByText('pending reply')).toBeTruthy();
    // Writing goes on (issue #3811); only sending waits.
    const box = within(thread).getByRole('textbox', { name: 'Reply to bea' });
    expect(box).toHaveProperty('disabled', false);
    fireEvent.change(box, { target: { value: 'waiting' } });
    expect(within(thread).getByRole('button', { name: 'Send reply' })).toHaveProperty('disabled', true);
  });

  it.each([
    { root: 'in the channel’s window', shown: [root(), reply(2)] },
    { root: 'older than the channel’s window', shown: [reply(2)] },
  ])('keeps the box, its focus and its text through a break, and sends once when asked after it, with the root $root (issue #3811)', async ({ shown }) => {
    const load = vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2)] } });
    const send = vi.fn();
    const { rerender } = view(shown, [], send);
    fireEvent.click(screen.getByRole('button', { name: openName }));
    const thread = await screen.findByRole('region', { name: threadName });
    const box = await within(thread).findByRole<HTMLTextAreaElement>('textbox', { name: 'Reply to bea' });
    box.focus();
    fireEvent.change(box, { target: { value: 'half a' } });

    rerender(conversation(shown, [], send, 'reconnecting'));
    expect(document.activeElement).toBe(box);
    expect(box.disabled).toBe(false);
    expect(document.getElementById(box.getAttribute('aria-describedby') ?? '')?.textContent).toBe(replyPausedText);
    fireEvent.change(box, { target: { value: 'half a reply' } });
    fireEvent.keyDown(box, { key: 'Enter' });
    fireEvent.submit(box.closest('form') as HTMLFormElement);
    expect(send).not.toHaveBeenCalled();
    expect(within(thread).getByRole('alert').textContent).toBe(`${heldText} ${replyPausedText}`);

    // Back, and the thread is still being read: an old root may be gone.
    let answer: (value: Awaited<ReturnType<typeof api.loadThread>>) => void = () => undefined;
    load.mockReturnValueOnce(new Promise((resolve) => { answer = resolve; }));
    rerender(conversation(shown, [], send));
    expect(document.activeElement).toBe(box);
    expect(box.value).toBe('half a reply');
    if (!shown.some((message) => message.id === 1)) {
      expect(within(thread).getByRole('alert').textContent).toBe(`${heldText} ${replyWaitsText}`);
      fireEvent.keyDown(box, { key: 'Enter' });
      fireEvent.submit(box.closest('form') as HTMLFormElement);
      expect(send).not.toHaveBeenCalled();
    }
    await act(async () => { answer({ ok: true, value: { messages: [root(), reply(2)] } }); await Promise.resolve(); });
    expect(within(thread).getByRole('alert').textContent).toBe(heldOverText);
    fireEvent.keyDown(box, { key: 'Enter', repeat: true });
    expect(send).not.toHaveBeenCalled();
    fireEvent.keyDown(box, { key: 'Enter' });
    expect(send).toHaveBeenCalledExactlyOnceWith('half a reply', 1, undefined);
    expect(box.value).toBe('');
    expect(within(thread).queryByRole('alert')).toBeNull();
  });

  it.each([
    { then: 'sends once the thread itself has been read', found: true },
    { then: 'closes when the thread is gone', found: false },
  ])('takes no reply on the old copy of the root while older messages are read again, and $then (issue #3815)', async ({ found }) => {
    const load = vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2)] } });
    const send = vi.fn();
    const shown = [root(), reply(2)];
    const { rerender } = view(shown, [], send);
    fireEvent.click(screen.getByRole('button', { name: openName }));
    const box = await screen.findByRole<HTMLTextAreaElement>('textbox', { name: 'Reply to bea' });
    fireEvent.change(box, { target: { value: 'kept' } });
    rerender(conversation(shown, [], send, 'reconnecting'));
    let answer: (value: Awaited<ReturnType<typeof api.loadThread>>) => void = () => undefined;
    load.mockReturnValueOnce(new Promise((resolve) => { answer = resolve; }));
    rerender(cloneElement(conversation(shown, [], send), { rereading: true }));
    expect(screen.getByText('This conversation may be out of date')).toBeTruthy();
    expect(screen.getByText(replyWaitsText)).toBeTruthy();
    fireEvent.keyDown(box, { key: 'Enter' });
    expect(send).not.toHaveBeenCalled();
    await act(async () => {
      answer(found ? { ok: true, value: { messages: shown } } : { ok: false, failure: 'invalid', code: 'thread_not_found' });
      await Promise.resolve();
    });
    expect(screen.getByText('This conversation may be out of date')).toBeTruthy();
    expect(screen.queryByText(replyWaitsText)).toBeNull();
    if (found) {
      fireEvent.keyDown(box, { key: 'Enter' });
      expect(send).toHaveBeenCalledExactlyOnceWith('kept', 1, undefined);
    }
    expect(box.isConnected).toBe(found);
  });

  it('reads a long thread from its root again after a break, also by Try again', async () => {
    const load = vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2)], next_after: 2 } });
    const send = vi.fn();
    const { rerender } = view([reply(3)], [], send);
    fireEvent.click(screen.getByRole('button', { name: openName }));
    const box = await screen.findByRole<HTMLTextAreaElement>('textbox', { name: 'Reply to bea' });
    fireEvent.change(box, { target: { value: 'kept' } });
    rerender(conversation([reply(3)], [], send, 'reconnecting'));
    load.mockClear();
    load.mockResolvedValueOnce({ ok: false, failure: 'network' });
    rerender(conversation([reply(3)], [], send));
    await screen.findByText('Cannot load this thread.');
    // The page is connected: it doesn't say that it is reconnecting.
    expect(screen.queryByText(replyPausedText)).toBeNull();
    expect(screen.getByText(replyWaitsText)).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    await waitFor(() => { expect(screen.queryByText(replyWaitsText)).toBeNull(); });
    expect(load.mock.calls.map((call) => call[2])).toEqual([0, 0]);
    fireEvent.keyDown(box, { key: 'Enter' });
    expect(send).toHaveBeenCalledExactlyOnceWith('kept', 1, undefined);
  });

  it('shows the archived line in place of the box when the channel is archived in the break', async () => {
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2)] } });
    const { rerender } = view([root(), reply(2)]);
    openReply();
    await screen.findByRole('textbox', { name: 'Reply to bea' });
    rerender(cloneElement(conversation([root(), reply(2)], [], vi.fn(), 'reconnecting'), { archived: true }));
    expect(screen.queryByRole('textbox', { name: 'Reply to bea' })).toBeNull();
  });

  it('takes the box away when the root was removed during the break', async () => {
    const load = vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2)] } });
    const { rerender } = view([reply(2)]);
    fireEvent.click(screen.getByRole('button', { name: openName }));
    await screen.findByRole('textbox', { name: 'Reply to bea' });
    rerender(conversation([reply(2)], [], vi.fn(), 'reconnecting'));
    load.mockResolvedValue({ ok: true, value: { messages: [{ ...root(), body: 'removed', removed: true }, reply(2)] } });
    rerender(conversation([reply(2)]));
    await waitFor(() => { expect(screen.queryByRole('textbox', { name: 'Reply to bea' })).toBeNull(); });
  });

  it('shows an error and retries the initial page', async () => {
    const load = vi.spyOn(api, 'loadThread')
      .mockResolvedValueOnce({ ok: false, failure: 'network' })
      .mockResolvedValueOnce({ ok: true, value: { messages: [root()] } });
    view([root()]);
    openReply();
    await screen.findByRole('alert');
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    await screen.findByRole('textbox', { name: 'Reply to bea' });
    expect(load).toHaveBeenCalledTimes(2);
  });

  it('shows a reply that arrives live once, and again once after a reconnect refetch', async () => {
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2)] } });
    const { rerender } = view([root(), reply(2)]);
    fireEvent.click(screen.getByRole('button', { name: openName }));
    const thread = await screen.findByRole('region', { name: threadName });
    expect(within(thread).getAllByRole('listitem')).toHaveLength(2);
    rerender(conversation([root(), reply(2), reply(3)]));
    expect(within(thread).getAllByText('reply 3')).toHaveLength(1);
    // After a reconnect the history is read again and holds the same replies.
    rerender(conversation([root(), reply(2), reply(3)], [], vi.fn(), 'reconnecting'));
    rerender(conversation([root(), reply(2), reply(3)]));
    expect(within(thread).getAllByRole('listitem')).toHaveLength(3);
  });

  it('offers a reply only on a root, never on a reply', () => {
    view([root(), reply(2)]);
    const rootButton = messageRow(1).getByRole('button', { name: menuName });
    expect(screen.queryByRole('button', { name: /^Reply to / })).toBeNull();
    fireEvent.click(rootButton);
    expect(messageRow(1).getByRole('menuitem', { name: 'Reply' })).toBeTruthy();
    fireEvent.click(rootButton);
    fireEvent.click(messageRow(2).getByRole('button', { name: menuName }));
    expect(messageRow(2).queryByRole('menuitem', { name: 'Reply' })).toBeNull();
    expect(screen.getByRole('button', { name: openName })).toBeTruthy();
  });

  it('opens the thread of a reply whose root is not loaded, by the root id', async () => {
    const load = vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2)] } });
    view([reply(2)]);
    fireEvent.click(screen.getByRole('button', { name: openName }));
    const thread = await screen.findByRole('region', { name: threadName });
    expect(load).toHaveBeenCalledWith('general', 1, 0);
    expect(within(thread).getByText('root')).toBeTruthy();
    expect(within(thread).getByRole('textbox', { name: 'Reply to bea' })).toBeTruthy();
    fireEvent.click(within(thread).getByRole('button', { name: 'Close thread' }));
    expect(document.activeElement).toBe(screen.getByRole('button', { name: openName }));
  });

  it('closes on Escape and returns focus to Open thread', async () => {
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2)] } });
    view([root(), reply(2)]);
    const opener = screen.getByRole('button', { name: openName });
    fireEvent.click(opener);
    const thread = await screen.findByRole('region', { name: threadName });
    fireEvent.keyDown(within(thread).getByRole('heading', { name: 'Thread' }), { key: 'Escape' });
    expect(screen.queryByRole('region', { name: threadName })).toBeNull();
    expect(document.activeElement).toBe(opener);
  });

  it('offers Open thread only for replies to other threads while one is open', async () => {
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2), reply(3)] } });
    view([root(), reply(2), reply(3), { ...root(), id: 4 }, { ...reply(5), thread_root_id: 4 }]);
    const opener = messageRow(2).getByRole('button', { name: openName });
    fireEvent.click(opener);
    const thread = await screen.findByRole('region', { name: threadName });

    expect(messageRow(2).queryByRole('button', { name: openName })).toBeNull();
    expect(messageRow(3).queryByRole('button', { name: openName })).toBeNull();
    expect(messageRow(5).getByRole('button', { name: openName })).toBeTruthy();
    expect(screen.getByRole('textbox', { name: 'Message #general (outside the thread)' })).toBeTruthy();

    fireEvent.click(within(thread).getByRole('button', { name: 'Close thread' }));
    expect(messageRow(2).getByRole('button', { name: openName })).toBe(document.activeElement);
    expect(screen.getByRole('textbox', { name: 'Message #general' })).toBeTruthy();
  });

  it('keeps loaded pages and does not refetch when an unrelated message arrives', async () => {
    const load = vi.spyOn(api, 'loadThread')
      .mockResolvedValueOnce({ ok: true, value: { messages: [root(), reply(2)], next_after: 2 } })
      .mockResolvedValueOnce({ ok: true, value: { messages: [reply(3)] } });
    const { rerender } = view([root(), reply(2)]);
    fireEvent.click(screen.getByRole('button', { name: openName }));
    const thread = await screen.findByRole('region', { name: threadName });
    fireEvent.click(await within(thread).findByRole('button', { name: 'Load more replies' }));
    await within(thread).findByText('reply 3');
    const other: MessageV2 = { ...root(), id: 9, body: 'elsewhere' };
    rerender(conversation([root(), reply(2), other]));
    expect(within(thread).getByText('reply 3')).toBeTruthy();
    expect(within(thread).getByText('reply 2')).toBeTruthy();
    expect(load).toHaveBeenCalledTimes(2);
  });

  it('keeps the phone feed out of read tracking during live arrivals and reconnect catch-up', async () => {
    phoneViewport();
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2)] } });
    const onBottom = vi.fn();
    const initial = [root(), reply(2)];
    const { rerender } = render(cloneElement(conversation(initial), { onBottom }));
    const log = screen.getByRole('log', { name: 'Messages' });
    let height = 1000;
    Object.defineProperties(log, {
      clientHeight: { value: 400 },
      scrollHeight: { get: () => height },
    });
    log.scrollTop = 600;
    fireEvent.scroll(log);
    expect(onBottom).toHaveBeenLastCalledWith(true);
    fireEvent.click(screen.getByRole('button', { name: openName }));
    const close = await screen.findByRole('button', { name: 'Close thread' });
    expect(onBottom).toHaveBeenLastCalledWith(false);
    onBottom.mockClear();

    const arrived = [...initial, { ...root(), id: 3, body: 'live arrival' }];
    height = 1200;
    rerender(cloneElement(conversation(arrived), { onBottom }));
    rerender(cloneElement(conversation(arrived, [], vi.fn(), 'reconnecting'), { onBottom }));
    height = 1400;
    rerender(cloneElement(conversation([...arrived, { ...root(), id: 4, body: 'caught up' }]), { onBottom }));
    fireEvent.scroll(log);
    expect(log.scrollTop).toBe(600);
    expect(onBottom).not.toHaveBeenCalled();

    // jsdom has no row layout: the two arrivals sit below the 400 px view.
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
      return this.parentElement?.parentElement === log && Number(this.dataset.messageId) >= 3 ? new DOMRect(0, 1000, 200, 100) : new DOMRect();
    });
    fireEvent.click(close);
    expect(log.scrollTop).toBe(600);
    expect(onBottom).toHaveBeenLastCalledWith(false);
    const latest = screen.getByRole('button', { name: /^Jump to latest/ });
    expect(latest.textContent).toBe('Jump to latest (2 newer messages)');
    fireEvent.click(latest);
    expect(onBottom).toHaveBeenLastCalledWith(true);
  });

  it('reveals and focuses a linked top-level message when a phone thread is open', async () => {
    phoneViewport();
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2)] } });
    const messages = [root(), reply(2), { ...root(), id: 3, body: 'link destination' }];
    const { rerender } = view(messages);
    fireEvent.click(screen.getByRole('button', { name: openName }));
    const composer = await screen.findByRole('textbox', { name: 'Reply to bea' });
    fireEvent.change(composer, { target: { value: 'keep this draft' } });

    rerender(cloneElement(conversation(messages), { highlightedId: 3 }));
    expect(screen.queryByRole('region', { name: threadName })).toBeNull();
    const destination = messageRow(3).getByText('link destination').closest('li');
    expect(document.activeElement).toBe(destination);
    expect(destination?.closest('[inert]')).toBeNull();

    fireEvent.click(screen.getByRole('button', { name: openName }));
    expect(screen.getByRole('textbox', { name: 'Reply to bea' })).toHaveProperty('value', 'keep this draft');
  });

  it('goes to the same feed message again when asked again with a phone thread open', async () => {
    phoneViewport();
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2)] } });
    const messages = [root(), reply(2), { ...root(), id: 3, body: 'link destination' }];
    const { rerender } = view(messages);
    rerender(cloneElement(conversation(messages), { highlightedId: 3, highlightRequest: 1 }));
    fireEvent.click(screen.getByRole('button', { name: openName }));
    await screen.findByRole('region', { name: threadName });

    // The same message, still highlighted, asked for a second time.
    rerender(cloneElement(conversation(messages), { highlightedId: 3, highlightRequest: 2 }));
    expect(screen.queryByRole('region', { name: threadName })).toBeNull();
    const destination = messageRow(3).getByText('link destination').closest('li');
    expect(document.activeElement).toBe(destination);
    expect(destination?.closest('[inert]')).toBeNull();
  });

  it('answers a Remove question in the feed before a phone thread covers it', async () => {
    phoneViewport();
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2)] } });
    const mine: MessageV2 = { ...root(), id: 5, author_id: 2, body: 'mine' };
    render(<ModerationScope who={{ id: 2, kind: 'human', name: 'ada', role: 'member', permissions: [] }} members={[]} guest={false}>{conversation([root(), reply(2), mine])}</ModerationScope>);
    const row = messageRow(5);
    fireEvent.click(row.getByRole('button', { name: `More actions for ada's message, ${clock(at)}` }));
    fireEvent.click(row.getByRole('menuitem', { name: 'Remove' }));
    const cancel = row.getByRole('button', { name: 'Cancel' });
    const open = screen.getByRole('button', { name: openName });
    open.focus();

    fireEvent.click(open);
    expect(screen.queryByRole('region', { name: threadName })).toBeNull();
    expect(document.activeElement).toBe(cancel);
    expect(cancel.closest('[inert]')).toBeNull();

    fireEvent.click(cancel);
    fireEvent.click(screen.getByRole('button', { name: openName }));
    expect(await screen.findByRole('region', { name: threadName })).toBeTruthy();
  });

  it('gives way to a pending Jump to first unread when a phone thread opens', async () => {
    phoneViewport();
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2)] } });
    const messages = [root(), reply(2), { ...root(), id: 3, body: 'later' }];
    const { rerender } = render(cloneElement(conversation(messages), { chat: { ...chat(messages), older: 'loading' }, openingMark: 1 }));
    fireEvent.click(screen.getByRole('button', { name: 'Jump to first unread' }));
    expect(screen.getByRole('button', { name: 'Loading first unread…' })).toBeTruthy();
    const open = screen.getByRole('button', { name: openName });
    fireEvent.click(open);
    await screen.findByRole('region', { name: threadName });

    // The older page arrives while the thread covers the feed.
    rerender(cloneElement(conversation(messages), { openingMark: 1 }));
    fireEvent.click(screen.getByRole('button', { name: 'Close thread' }));
    expect(screen.queryByRole('region', { name: threadName })).toBeNull();
    expect(document.activeElement).toBe(open);
    expect(screen.getByRole('button', { name: 'Jump to first unread' })).toBeTruthy();
  });

  it('gives the focus to the message in the phone view when a blocked author removes it', async () => {
    phoneViewport();
    const mine = { ...reply(2, 'my answer'), author_id: 2 };
    const after = (first: MessageV2) => <BlocksProvider value={blocks(3)}>{conversation([first, mine])}</BlocksProvider>;
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), mine] } });
    const { rerender } = render(after(root()));
    fireEvent.click(screen.getByRole('button', { name: `Open thread for ada's message, ${clock(at)}` }));
    const thread = await screen.findByRole('region', { name: 'Thread' });
    const box = within(thread).getByRole('textbox', { name: 'Reply in thread' });
    box.focus();
    expect(document.activeElement).toBe(box);

    rerender(after({ ...root(), body: 'This message was removed by its author.', removed: true }));

    expect(box.isConnected).toBe(false);
    expect(document.activeElement).toBe(thread.querySelector('.messages > [data-message-id="1"]'));
  });

  it('keeps a thread under a blocked root shown when the window widens', async () => {
    const setPhone = phoneViewport();
    const mine = { ...reply(2, 'my answer'), author_id: 2 };
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), mine] } });
    render(<BlocksProvider value={blocks(3)}>{conversation([root(), mine])}</BlocksProvider>);
    expect(messageRow(1).getByText('Blocked message')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: `Open thread for ada's message, ${clock(at)}` }));
    const thread = await screen.findByRole('region', { name: 'Thread' });
    expect(thread.closest('.log')).toBeNull();

    setPhone(false);
    expect(screen.getByRole('region', { name: 'Thread' })).toBe(thread);
    expect(thread.isConnected).toBe(true);
    expect(thread.closest('.log > .messages > li.blocked')).not.toBeNull();
  });

  it('keeps the thread and its loaded pages across the breakpoint while a feed message is highlighted', async () => {
    const setPhone = phoneViewport(false);
    const load = vi.spyOn(api, 'loadThread')
      .mockResolvedValueOnce({ ok: true, value: { messages: [root(), reply(2)], next_after: 2 } })
      .mockResolvedValue({ ok: true, value: { messages: [reply(3)] } });
    render(cloneElement(conversation([root(), reply(2), { ...root(), id: 4, body: 'link destination' }]), { highlightedId: 4 }));
    expect(document.activeElement).toBe(messageRow(4).getByText('link destination').closest('li'));
    fireEvent.click(screen.getByRole('button', { name: openName }));
    const thread = await screen.findByRole('region', { name: threadName });
    fireEvent.click(await within(thread).findByRole('button', { name: 'Load more replies' }));
    await within(thread).findByText('reply 3');
    const heading = within(thread).getByRole('heading', { name: 'Thread' });
    heading.focus();
    const log = document.querySelector<HTMLElement>('.log');
    if (log === null) throw new Error('Missing feed');

    setPhone(true);
    expect(screen.getByRole('region', { name: threadName })).toBe(thread);
    expect(document.activeElement).toBe(heading);
    // Reply 3 sits 300 px down the phone's thread view, or 700 px down the
    // feed; every other part of the thread is above both views.
    const shown = within(thread).getByText('reply 3').closest('li');
    if (shown === null) throw new Error('Missing reply');
    vi.spyOn(shown, 'getBoundingClientRect').mockImplementation(() => (
      thread.closest('.log') === null ? new DOMRect(0, 300 - thread.scrollTop, 100, 40) : new DOMRect(0, 700 - log.scrollTop, 100, 40)
    ));
    thread.scrollTop = 140;

    setPhone(false);
    expect(screen.getByRole('region', { name: threadName })).toBe(thread);
    expect(log.contains(thread)).toBe(true);
    // The reply the reader was at stays 160 px below the top of the view.
    expect(log.scrollTop).toBe(540);
    expect(document.activeElement).toBe(heading);

    setPhone(true);
    expect(screen.getByRole('region', { name: threadName })).toBe(thread);
    expect(thread.closest('.log')).toBeNull();
    expect(within(thread).getByText('reply 3')).toBeTruthy();
    expect(thread.scrollTop).toBe(140);
    expect(document.activeElement).toBe(heading);
    expect(load).toHaveBeenCalledTimes(2);
  });

  it('keeps the reply draft when loading older history moves the thread anchor', async () => {
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2), reply(3)] } });
    const { rerender } = view([reply(3)]);
    fireEvent.click(screen.getByRole('button', { name: openName }));
    const box = await screen.findByRole('textbox', { name: 'Reply to bea' });
    fireEvent.change(box, { target: { value: 'half written' } });
    rerender(conversation([root(), reply(2), reply(3)]));
    expect(screen.getByRole('textbox', { name: 'Reply to bea' })).toHaveProperty('value', 'half written');
  });
});

describe('blocking a thread author', () => {
  const privateRoot = { ...root({ kind: 'net', net_id: 4 }), body: 'First message' };
  const otherReply = reply(2, 'Another message');
  const myReply = { ...reply(3, 'My reply'), author_id: 2 };
  const messages = [privateRoot, otherReply, myReply];
  const withBlocks = (...ids: number[]) => <BlocksProvider value={blocks(...ids)}>{conversation(messages, [], vi.fn(), 'open', 7)}</BlocksProvider>;

  beforeEach(() => {
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages } });
  });

  it('keeps the same open thread and collapses both messages by the blocked author', async () => {
    const { rerender } = render(withBlocks());
    openReply();
    const thread = await screen.findByRole('region', { name: threadName });
    const box = within(thread).getByRole('textbox', { name: 'Reply to bea' });
    box.focus();

    rerender(withBlocks(3));

    expect(thread.isConnected).toBe(true);
    expect(screen.getByRole('region', { name: 'Thread' })).toBe(thread);
    expect(within(thread).getAllByText('Blocked message')).toHaveLength(2);
    expect(within(thread).queryByText(privateRoot.body)).toBeNull();
    expect(within(thread).queryByText(otherReply.body)).toBeNull();
    // Who reads the reply is still said: it names nobody.
    expect(within(thread).getByText('→ net blue;').closest('p')?.textContent).toBe('Replying to → net blue; the audience cannot be changed.');
    expect(within(thread).getByText(myReply.body)).toBeTruthy();
    expect(within(thread).getByRole('textbox', { name: 'Reply in thread' })).toBe(box);
    expect(document.activeElement).toBe(box);
  });

  it('keeps a half-typed reply through the block and when the thread opens again', async () => {
    const { rerender, unmount } = render(withBlocks());
    openReply();
    const box = await screen.findByRole('textbox', { name: 'Reply to bea' });
    fireEvent.change(box, { target: { value: 'Half written' } });

    rerender(withBlocks(3));

    expect(screen.getByRole('region', { name: /Thread/ }).contains(box)).toBe(true);
    expect(box).toHaveProperty('value', 'Half written');
    unmount();
    render(withBlocks(3));
    expect(await screen.findByRole('textbox', { name: 'Reply in thread' })).toHaveProperty('value', 'Half written');
  });

  it('gives the focus to the message when a blocked author removes it', async () => {
    const after = (first: MessageV2) => <BlocksProvider value={blocks(3)}>{conversation([first, otherReply, myReply], [], vi.fn(), 'open', 7)}</BlocksProvider>;
    const { rerender } = render(after(privateRoot));
    fireEvent.click(messageRow(3).getByRole('button', { name: /^Open thread for ada/ }));
    const box = await screen.findByRole('textbox', { name: 'Reply in thread' });
    box.focus();
    expect(document.activeElement).toBe(box);

    rerender(after({ ...privateRoot, body: 'This message was removed by its author.', removed: true }));

    expect(box.isConnected).toBe(false);
    expect(document.activeElement).toBe(document.querySelector('.log > .messages > li[data-message-id="1"]'));
  });

  it('restores the author, root and replies in place when unblocked', async () => {
    const { rerender } = render(withBlocks(3));
    fireEvent.click(messageRow(3).getByRole('button', { name: /^Open thread for ada/ }));
    const heading = await screen.findByRole('heading', { name: 'Thread' });
    const thread = heading.closest('section');

    rerender(withBlocks());

    const restored = screen.getByRole('region', { name: threadName });
    expect(restored).toBe(thread);
    expect(within(restored).getByText(privateRoot.body)).toBeTruthy();
    expect(within(restored).getByText(otherReply.body)).toBeTruthy();
    expect(within(restored).getByRole('textbox', { name: 'Reply to bea' })).toBeTruthy();
    expect(within(restored).queryByText('Blocked message')).toBeNull();
  });
});

describe('what a reply answers', () => {
  const line = (id: number) => document.querySelector(`[data-message-id="${String(id)}"]`) as HTMLElement;

  it('quotes an image-only spoiler root by its shown names, never the prefix', () => {
    const payload = { schema: 'conch.file_attachment.v1', data: { file_ids: [1, 2] } };
    view([{ ...root(), body: 'SPOILER_a.png, SPOILER_b.png', payload }, reply(2)]);
    expect(within(line(2)).getByText('Replying to bea: a.png, b.png')).toBeTruthy();
  });

  it('quotes an image-only spoiler root whose names hold ", " by its shown names, once they are known', () => {
    const payload = { schema: 'conch.file_attachment.v1', data: { file_ids: [1, 2] } };
    forgetFileNames();
    view([{ ...root(), body: 'SPOILER_trip, day 1.png, SPOILER_other.png', payload }, reply(2)]);
    // Names not known yet: today's behaviour.
    expect(within(line(2)).getByText('Replying to bea: SPOILER_trip, day 1.png, SPOILER_other.png')).toBeTruthy();
    act(() => {
      rememberFileName(1, 'SPOILER_trip, day 1.png');
      rememberFileName(2, 'SPOILER_other.png');
    });
    expect(within(line(2)).getByText('Replying to bea: trip, day 1.png, other.png')).toBeTruthy();
    forgetFileNames();
  });

  it('quotes the first line of a held root, with its author', () => {
    view([{ ...root(), body: 'anyone up for game night?\nsecond line' }, reply(2)]);
    expect(within(line(2)).getByText('Replying to bea: anyone up for game night?')).toBeTruthy();
    const context = within(line(2)).getByText(/^Replying to/);
    expect(line(2).getAttribute('aria-describedby')).toBe(context.id);
    expect(within(line(1)).queryByText(/^Replying to/)).toBeNull();
  });

  it('hides a collapsed root from the reply text and accessible description until Show', () => {
    const messages = [{ ...root(), body: 'private words' }, { ...reply(2), author_id: 2 }, { ...root(), id: 3 }];
    render(<BlocksProvider value={blocks(3)}>{conversation(messages)}</BlocksProvider>);

    expect(within(line(2)).getByText('Replying to a blocked message')).toBeTruthy();
    expect(screen.getByRole('listitem', { description: 'Replying to a blocked message' })).toBe(line(2));
    expect(line(2).outerHTML).not.toMatch(/bea|private words/);

    fireEvent.click(within(line(1)).getByRole('button', { name: 'Show' }));
    expect(screen.getByRole('listitem', { description: 'Replying to bea: private words' })).toBe(line(2));
    expect(within(line(3)).getByText('Blocked message')).toBeTruthy();
  });

  it('restores a quote on unblock and still describes own and missing roots', () => {
    const messages = [
      root(), { ...reply(2), author_id: 2 },
      { ...root(), id: 3, author_id: 2, body: 'my message' }, { ...reply(4), author_id: 2, thread_root_id: 3 },
      { ...reply(5), author_id: 2, thread_root_id: 99 },
    ];
    const page = (value: Blocks) => <BlocksProvider value={value}>{conversation(messages)}</BlocksProvider>;
    const { rerender } = render(page(blocks(3)));
    expect(within(line(4)).getByText('Replying to ada: my message')).toBeTruthy();
    expect(within(line(5)).getByText('Reply in a thread')).toBeTruthy();
    expect(within(line(2)).getByText('Replying to a blocked message')).toBeTruthy();

    rerender(page(blocks()));
    expect(within(line(2)).getByText('Replying to bea: root')).toBeTruthy();
  });

  it('restores the thread name and reply box label when its root is shown there', async () => {
    const messages = [root(), { ...reply(2), author_id: 2 }];
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages } });
    render(<BlocksProvider value={blocks(3)}>{conversation(messages)}</BlocksProvider>);
    fireEvent.click(within(line(2)).getByRole('button', { name: /^Open thread for ada/ }));
    const thread = await screen.findByRole('region', { name: 'Thread' });
    expect(within(thread).getByRole('textbox', { name: 'Reply in thread' })).toBeTruthy();
    fireEvent.click(within(thread).getByRole('button', { name: 'Show' }));
    expect(screen.getByRole('region', { name: threadName })).toBe(thread);
    expect(within(thread).getByRole('textbox', { name: 'Reply to bea' })).toBeTruthy();
    expect(within(line(1)).getByText('Blocked message')).toBeTruthy();
  });

  it('cuts a long first line and renders markup as text', () => {
    view([{ ...root(), body: `<b>x</b>${'y'.repeat(100)}` }, reply(2)]);
    const text = within(line(2)).getByText(/^Replying to/).textContent;
    expect(text.startsWith('Replying to bea: <b>x</b>yyy')).toBe(true);
    expect(text.endsWith('…')).toBe(true);
    expect(Array.from(text.slice('Replying to bea: '.length)).length).toBe(81);
    expect(line(2).querySelector('b')).toBeNull();
  });

  it('says Reply in a thread when the root is not held', () => {
    view([reply(2)]);
    expect(within(line(2)).getByText('Reply in a thread')).toBeTruthy();
    expect(within(line(2)).queryByText(/^Replying to/)).toBeNull();
  });

  it('counts replies on the root: none, one, three, and one more live', () => {
    const { rerender } = view([root()]);
    expect(within(line(1)).queryByRole('button', { name: /repl(y|ies)$/ })).toBeNull();
    rerender(conversation([root(), reply(2)]));
    expect(within(line(1)).getByRole('button', { name: '1 reply' })).toBeTruthy();
    rerender(conversation([root(), reply(2), reply(3), reply(4)]));
    expect(within(line(1)).getByRole('button', { name: '3 replies' })).toBeTruthy();
    rerender(conversation([root(), reply(2), reply(3), reply(4), reply(5)]));
    expect(within(line(1)).getByRole('button', { name: '4 replies' })).toBeTruthy();
  });

  it('opens the thread from the count and labels the box by the root author', async () => {
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2)] } });
    view([root(), reply(2)]);
    fireEvent.click(within(line(1)).getByRole('button', { name: '1 reply' }));
    const thread = await screen.findByRole('region', { name: threadName });
    expect(within(thread).getByRole('textbox', { name: 'Reply to bea' })).toBeTruthy();
    expect(within(thread).queryByText(/^Replying to bea:/)).toBeNull();
  });
});

describe('a half-typed reply kept across a reload (issue #1080)', () => {
  const keep = (replies: Record<string, Record<string, string>>) => { window.sessionStorage.setItem('conch.web.drafts', JSON.stringify({ principal: 2, drafts: {}, targets: {}, edits: {}, replies })); };
  const kept = () => (JSON.parse(window.sessionStorage.getItem('conch.web.drafts') ?? '{}') as { replies?: unknown }).replies;
  const root2 = (): MessageV2 => ({ ...root(), id: 5, body: 'second root' });

  it('keeps what is typed, by root, and nothing else', async () => {
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root()] } });
    view([root()], [], vi.fn(), 'open', 7);
    openReply();
    fireEvent.change(await screen.findByRole('textbox', { name: 'Reply to bea' }), { target: { value: 'half typed' } });
    await waitFor(() => { expect(kept()).toEqual({ '7': { '1': 'half typed' } }); });
  });

  it('restores the text into the thread, reopened, and sends it as a reply to that root', async () => {
    keep({ '7': { '1': 'half typed' } });
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root()] } });
    const onReplySend = vi.fn();
    view([root()], [], onReplySend, 'open', 7);
    const box = await screen.findByRole('textbox', { name: 'Reply to bea' });
    expect(box).toHaveProperty('value', 'half typed');
    fireEvent.click(screen.getByRole('button', { name: 'Send reply' }));
    expect(onReplySend).toHaveBeenCalledWith('half typed', 1, undefined);
    await waitFor(() => { expect(kept()).toBeUndefined(); });
  });

  it('brings back two drafts, each under its own root', async () => {
    keep({ '7': { '1': 'first', '5': 'second' } });
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), root2()] } });
    view([root(), root2()], [], vi.fn(), 'open', 7);
    expect(await screen.findByRole('textbox', { name: 'Reply to bea' })).toHaveProperty('value', 'second');
    openReply();
    await waitFor(() => { expect(screen.getByRole('textbox', { name: 'Reply to bea' })).toHaveProperty('value', 'first'); });
  });

  it('drops a draft whose root is not held, silently, and opens nothing', async () => {
    keep({ '7': { '9': 'orphan' } });
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [] } });
    view([root()], [], vi.fn(), 'open', 7);
    await waitFor(() => { expect(kept()).toBeUndefined(); });
    expect(screen.queryByRole('region', { name: /Thread around/ })).toBeNull();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('forgets the draft when the text is emptied or the thread is closed', async () => {
    keep({ '7': { '1': 'half typed' } });
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root()] } });
    view([root()], [], vi.fn(), 'open', 7);
    fireEvent.change(await screen.findByRole('textbox', { name: 'Reply to bea' }), { target: { value: '' } });
    await waitFor(() => { expect(kept()).toBeUndefined(); });
  });

  it('writes and deletes nothing while the history loads, then settles: the orphan goes, the root restores', async () => {
    keep({ '7': { '1': 'half typed', '9': 'orphan', '2': 'to a reply' } });
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2)] } });
    const before = window.sessionStorage.getItem('conch.web.drafts');
    const loading = (messages: readonly MessageV2[]) => cloneElement(conversation(messages, [], vi.fn(), 'open', 7), { chat: { ...chat(messages), history: 'loading' as const } });
    const { rerender } = render(loading([]));
    await Promise.resolve();
    expect(window.sessionStorage.getItem('conch.web.drafts')).toBe(before);
    expect(screen.queryByRole('region', { name: /Thread around/ })).toBeNull();
    rerender(loading([root(), reply(2)]));
    expect(window.sessionStorage.getItem('conch.web.drafts')).toBe(before);
    rerender(conversation([root(), reply(2)], [], vi.fn(), 'open', 7));
    expect(await screen.findByRole('textbox', { name: 'Reply to bea' })).toHaveProperty('value', 'half typed');
    await waitFor(() => { expect(kept()).toEqual({ '7': { '1': 'half typed' } }); });
  });

  it('restores a kept edit and a kept reply in one channel, neither overwriting the other', async () => {
    const mine: MessageV2 = { schema: 'conch.message.v2', id: 3, channel_id: 7, author_id: 2, created_at: new Date().toISOString(), body: 'my words' };
    window.sessionStorage.setItem('conch.web.drafts', JSON.stringify({ principal: 2, drafts: {}, targets: {}, edits: { '7': { message: 3, text: 'my edited words' } }, replies: { '7': { '1': 'half typed' } } }));
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root()] } });
    render(cloneElement(conversation([root(), mine], [], vi.fn(), 'open', 7), { onEdited: vi.fn() }));
    expect(await screen.findByRole('textbox', { name: 'Reply to bea' })).toHaveProperty('value', 'half typed');
    expect(await screen.findByDisplayValue('my edited words')).toBeTruthy();
    await waitFor(() => {
      const stored = JSON.parse(window.sessionStorage.getItem('conch.web.drafts') ?? '{}') as { edits?: unknown; replies?: unknown };
      expect(stored.edits).toEqual({ '7': { message: 3, text: 'my edited words', original: mine.body } });
      expect(stored.replies).toEqual({ '7': { '1': 'half typed' } });
    });
  });

  it('on a phone, a kept edit in the feed keeps the feed, and the kept reply waits for its thread', async () => {
    phoneViewport();
    const mine: MessageV2 = { schema: 'conch.message.v2', id: 3, channel_id: 7, author_id: 2, created_at: new Date().toISOString(), body: 'my words' };
    window.sessionStorage.setItem('conch.web.drafts', JSON.stringify({ principal: 2, drafts: {}, targets: {}, edits: { '7': { message: 3, text: 'my edited words' } }, replies: { '7': { '1': 'half typed' } } }));
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root()] } });
    render(cloneElement(conversation([root(), mine], [], vi.fn(), 'open', 7), { onEdited: vi.fn() }));
    const editor = await screen.findByDisplayValue('my edited words');
    expect(editor.closest('[inert]')).toBeNull();
    expect(screen.queryByRole('region', { name: threadName })).toBeNull();

    fireEvent.click(within(editor.closest('li') ?? document.body).getByRole('button', { name: 'Cancel' }));
    openReply();
    expect(await screen.findByRole('textbox', { name: 'Reply to bea' })).toHaveProperty('value', 'half typed');
  });

  it('closing a thread with text still in it forgets that draft across a remount, keeping the other', async () => {
    keep({ '7': { '1': 'first', '5': 'second' } });
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), root2()] } });
    const first = view([root(), root2()], [], vi.fn(), 'open', 7);
    expect(await screen.findByRole('textbox', { name: 'Reply to bea' })).toHaveProperty('value', 'second');
    fireEvent.click(screen.getByRole('button', { name: 'Close thread' }));
    await waitFor(() => { expect(kept()).toEqual({ '7': { '1': 'first' } }); });
    first.unmount();
    view([root(), root2()], [], vi.fn(), 'open', 7);
    expect(await screen.findByRole('textbox', { name: 'Reply to bea' })).toHaveProperty('value', 'first');
    expect(kept()).toEqual({ '7': { '1': 'first' } });
  });

  it('keeps no audience, and works with storage refused', async () => {
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root({ kind: 'net', net_id: 4 })] } });
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => { throw new Error('refused'); });
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('refused'); });
    view([root({ kind: 'net', net_id: 4 })], [], vi.fn(), 'open', 7);
    openReply();
    const box = await screen.findByRole('textbox', { name: 'Reply to bea' });
    fireEvent.change(box, { target: { value: 'still works' } });
    expect(box).toHaveProperty('value', 'still works');
    expect(screen.queryByRole('alert')).toBeNull();
  });
});

describe('an archived channel (issue #844)', () => {
  const archived = (messages: readonly MessageV2[]) => render(cloneElement(conversation(messages), { archived: true }));

  it('replaces the composer with one line, and still shows its history', () => {
    archived([root(), reply(2)]);
    expect(screen.getByText('This channel is archived.')).toBeTruthy();
    expect(screen.queryByRole('textbox')).toBeNull();
    expect(screen.queryByRole('button', { name: 'Send' })).toBeNull();
    expect(screen.getByText('root')).toBeTruthy();
  });

  it('keeps the composer for a live channel', () => {
    view([root()]);
    expect(screen.queryByText('This channel is archived.')).toBeNull();
    expect(screen.getByRole('textbox', { name: 'Message #general' })).toBeTruthy();
  });

  it('opens a thread to read, and takes no reply in it', async () => {
    vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [root(), reply(2)] } });
    archived([root(), reply(2)]);
    fireEvent.click(screen.getByRole('button', { name: openName }));
    const thread = await screen.findByRole('region', { name: threadName });
    expect(within(thread).getByText('reply 2')).toBeTruthy();
    expect(within(thread).queryByRole('textbox')).toBeNull();
    expect(within(thread).queryByRole('button', { name: 'Send reply' })).toBeNull();
    expect(within(thread).getByText('This channel is archived.')).toBeTruthy();
  });
});


it('focuses the message when its removal takes away the focused reply box', async () => {
  const first = root();
  vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [first] } });
  const { rerender } = view([first]);
  openReply();
  const box = await screen.findByRole('textbox', { name: 'Reply to bea' });
  const message = box.closest('.log > .messages > li');
  box.focus();
  expect(document.activeElement).toBe(box);

  rerender(conversation([{ ...first, body: 'This message was removed by its author.', removed: true }]));

  expect(box.isConnected).toBe(false);
  expect(document.activeElement).toBe(message);
});

it('scrubs fetched thread copies and late pages when live tombstones arrive', async () => {
  let receive: (message: MessageV2) => void = () => undefined;
  vi.spyOn(api, 'watchRemovals').mockImplementation((callback) => { receive = callback; return () => undefined; });
  let finish: (result: Awaited<ReturnType<typeof api.loadThread>>) => void = () => undefined;
  vi.spyOn(api, 'loadThread').mockReturnValue(new Promise((resolve) => { finish = resolve; }));
  view([root()]);
  openReply();
  const thread = await screen.findByRole('region', { name: threadName });
  const body = 'This message was removed by a moderator.';
  await act(async () => {
    receive({ ...reply(2), body, removed: true });
    finish({ ok: true, value: { messages: [root(), reply(2, 'secret reply')] } });
    await Promise.resolve();
  });
  expect(within(thread).queryByText('secret reply')).toBeNull();
  expect(within(thread).getByText(body)).toBeDefined();
  expect(within(thread).getAllByRole('listitem')).toHaveLength(2);
  await act(async () => { receive({ ...root(), body, removed: true }); await Promise.resolve(); });
  expect(within(thread).queryByText('root')).toBeNull();
  expect(within(thread).queryByRole('textbox')).toBeNull();
  expect(within(thread).getAllByText(body)).toHaveLength(2);
});
