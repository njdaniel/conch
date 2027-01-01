// "X is typing…" on the page (issue #1829): the line under the log and in a
// thread, what a screen reader is told, what the composer and the reply box
// say, and the setting. No network, no browser, no conchd.
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { useState } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { BlocksProvider, type Blocks } from './blocks';
import { Conversation } from './Conversation';
import type { MessageV2 } from './schema/message';
import type { Target } from './state/drafts';
import type { ChannelChat } from './state/messages';
import { setTypingOff, TypingBoard, typingClock, typingOff, TypingSender, type TypingDraft } from './typing';
import { TypingContext, typingQuiet, TypingSetting } from './TypingLine';
import type { LiveStatus, Person } from './useLiveChannel';

vi.mock('./api', async (original) => ({
  ...(await original<typeof import('./api')>()),
  loadThread: vi.fn(() => Promise.resolve({ ok: true, value: { messages: [] } })),
  channelAuthors: vi.fn(() => Promise.resolve({ ok: true, value: [] })),
  readReactions: vi.fn(() => Promise.resolve({ ok: false, failure: 'network' })),
}));

beforeEach(() => { vi.useFakeTimers(); });
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  setTypingOff(false);
  window.localStorage.clear();
  window.sessionStorage.clear();
});

const people = new Map<number, Person>([
  [2, { name: 'me', kind: 'human' }],
  [3, { name: 'Ann', kind: 'human' }],
  [4, { name: 'Bo', kind: 'agent' }],
]);
const channelTarget: Target = { net: null, whisper: null, refusal: null, note: null };
const message = (id: number, over: Partial<MessageV2> = {}): MessageV2 => ({ schema: 'conch.message.v2', id, channel_id: 7, author_id: 3, body: 'hello', created_at: '2026-12-31T12:00:00.000Z', ...over });
const chatOf = (...messages: MessageV2[]): ChannelChat => ({ byId: new Map(messages.map((m) => [m.id, m])), pending: [], sentIds: new Set(), history: 'ready', older: 'idle', exhausted: true, trimmed: false, dropped: 0, nextLocalId: 1, edits: new Map(), final: new Set() });
const blocking = (id: number): Blocks => ({ blocked: new Set([id]), list: [], loaded: true, block: () => Promise.resolve(true), unblock: () => Promise.resolve(true), signal: () => undefined });

type Page = { chat?: ChannelChat; target?: Target; archived?: boolean; blocks?: Blocks; live?: LiveStatus };

function page(first: Page & { draft?: string } = {}) {
  const board = new TypingBoard(typingClock);
  const sent: string[] = [];
  const sender = new TypingSender(typingClock, (draft: TypingDraft, stopped) => {
    sent.push(`${stopped ? 'stopped' : 'typing'} ${JSON.stringify(draft)}`);
    return Promise.resolve('ok');
  }, typingOff, { unsupported: false });
  const onSend = vi.fn();
  const context = { board, sender };
  function Harness({ chat = chatOf(message(40)), target = channelTarget, archived = false, blocks, live = 'open' }: Page) {
    const [draft, setDraft] = useState(first.draft ?? '');
    const conversation = (
      <Conversation channelId={7} channel="general" chat={chat} live={live} people={people} nets={new Map([[5, 'red']])} viewer={2} draft={draft} target={target} monitored={new Set()} archived={archived}
        onDraft={setDraft} onTarget={() => undefined} onSend={(body: string) => { onSend(body); setDraft(''); }} onReplySend={() => undefined} onRetrySend={() => undefined} onDismissSend={() => undefined}
        onLoadOlder={() => undefined} onReload={() => undefined} onBottom={() => undefined} />
    );
    return <TypingContext.Provider value={context}>{blocks === undefined ? conversation : <BlocksProvider value={blocks}>{conversation}</BlocksProvider>}</TypingContext.Provider>;
  }
  const view = render(<Harness {...first} />);
  const receive = (principal: number, ms = 8000, thread?: number) => {
    act(() => { board.receive({ schema: 'conch.typing.v1', channel_id: 7, principal_id: principal, expires_in_ms: ms, ...(thread === undefined ? {} : { thread_root_id: thread }) }); });
  };
  const lines = () => [...view.container.querySelectorAll('.typing-line')].map((line) => line.querySelector('.typing-words')?.textContent ?? '');
  const told = () => [...view.container.querySelectorAll('.typing-line [role="status"]')].map((line) => line.textContent);
  const type = async (box: HTMLElement, value: string) => {
    fireEvent.change(box, { target: { value } });
    await act(() => vi.advanceTimersByTimeAsync(0));
  };
  return { view, receive, lines, told, sent, type, onSend, again: (next: Page) => { view.rerender(<Harness {...next} />); }, wait: (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms)) };
}
const composer = () => screen.getByRole('textbox', { name: 'Message #general' });

describe('the line under the log', () => {
  it('names who is typing, people and agents alike, and ends by itself', async () => {
    const p = page();
    expect(p.lines()).toEqual(['']);
    p.receive(3);
    expect(p.lines()).toEqual(['Ann is typing…']);
    p.receive(4);
    expect(p.lines()).toEqual(['Ann and Bo are typing…']);
    p.receive(3, 0);
    expect(p.lines()).toEqual(['Bo is typing…']);
    await p.wait(8000);
    expect(p.lines()).toEqual(['']);
  });

  it('is one element whether or not anyone types, so nothing moves', () => {
    const p = page();
    const line = p.view.container.querySelector('.typing-line');
    p.receive(3);
    expect(p.view.container.querySelector('.typing-line')).toBe(line);
  });

  it('ends with their message, but not with one that was here before', () => {
    const p = page();
    p.receive(3);
    p.again({ chat: chatOf(message(40)) });
    expect(p.lines()).toEqual(['Ann is typing…']);
    p.again({ chat: chatOf(message(40), message(41, { author_id: 4 })) });
    expect(p.lines()).toEqual(['Ann is typing…']);
    p.again({ chat: chatOf(message(40), message(41, { author_id: 4 }), message(42)) });
    expect(p.lines()).toEqual(['']);
  });

  it('leaves out a blocked person, and the person themselves', () => {
    const p = page({ blocks: blocking(3) });
    p.receive(3);
    p.receive(2);
    expect(p.lines()).toEqual(['']);
    expect(p.told()).toEqual(['']);
    p.receive(4);
    expect(p.lines()).toEqual(['Bo is typing…']);
  });

  it('is not in an archived channel', () => {
    expect(page({ archived: true }).lines()).toEqual([]);
  });

  it('is read out once in a while, and never when it is no longer so', async () => {
    const p = page();
    p.receive(3);
    expect(p.told()).toEqual(['Ann is typing…']);
    p.receive(3, 0);
    expect(p.told()).toEqual(['']);
    p.receive(4);
    expect(p.told()).toEqual(['']);
    expect(p.lines()).toEqual(['Bo is typing…']);
    for (let i = 0; i < 4; i++) {
      await p.wait(typingQuiet / 4);
      p.receive(4);
    }
    expect(p.told()).toEqual(['Bo is typing…']);
  });
});

describe('a thread', () => {
  it('shows its own typing, and the channel does not', async () => {
    // The first message went to a net: the reply goes there, and its signal
    // names the thread alone, as the post does.
    const audience = { kind: 'net', net_id: 5 } as const;
    const p = page({ chat: chatOf(message(40, { audience }), message(41, { thread_root_id: 40, author_id: 4, audience })) });
    await p.wait(0);
    fireEvent.click(screen.getAllByRole('button', { name: /thread|replies|reply/i })[0] as HTMLElement);
    await p.wait(0);
    const thread = p.view.container.querySelector('.thread-view') as HTMLElement;
    p.receive(3, 8000, 40);
    p.receive(4);
    expect(thread.querySelector('.typing-line .typing-words')?.textContent).toBe('Ann is typing…');
    expect(p.lines().filter((line) => line !== '').sort()).toEqual(['Ann is typing…', 'Bo is typing…']);

    const box = thread.querySelector('textarea') as HTMLElement;
    await p.type(box, 'x');
    expect(p.sent).toEqual(['typing {"threadRootId":40}']);
    fireEvent.click(screen.getByRole('button', { name: 'Close thread' }));
    await p.wait(0);
    expect(p.sent).toEqual(['typing {"threadRootId":40}', 'stopped {"threadRootId":40}']);
  });
});

describe('what the composer says', () => {
  it('nothing for a draft put back, until the person types', async () => {
    const p = page({ draft: 'from before' });
    await p.wait(10_000);
    expect(p.sent).toEqual([]);
    await p.type(composer(), 'from before!');
    expect(p.sent).toEqual(['typing {}']);
  });

  it.each([
    ['sending', () => { fireEvent.click(screen.getByRole('button', { name: /^send/i })); }],
    ['emptying the box', () => { fireEvent.change(composer(), { target: { value: '' } }); }],
  ])('that it stopped, on %s', async (_what, end) => {
    const p = page();
    await p.type(composer(), 'x');
    end();
    await p.wait(0);
    expect(p.sent).toEqual(['typing {}', 'stopped {}']);
  });

  it('that it stopped, on leaving the channel', async () => {
    const p = page();
    await p.type(composer(), 'x');
    p.view.unmount();
    await p.wait(0);
    expect(p.sent).toEqual(['typing {}', 'stopped {}']);
  });

  it('it to the audience of the message alone', async () => {
    const p = page();
    await p.type(composer(), 'x');
    // A whisper to nobody yet is not the channel.
    p.again({ target: { ...channelTarget, whisper: [] } });
    await p.type(screen.getByRole('textbox', { name: /whisper/i }), 'xy');
    expect(p.sent).toEqual(['typing {}', 'stopped {}']);
    p.again({ target: { ...channelTarget, whisper: [3] } });
    await p.type(screen.getByRole('textbox', { name: /whisper/i }), 'xyz');
    p.again({ target: { ...channelTarget, net: 5 } });
    await p.type(screen.getByRole('textbox', { name: /net red/i }), 'xyza');
    expect(p.sent.slice(2)).toEqual([
      'typing {"audience":{"kind":"principals","principal_ids":[3]}}',
      'stopped {"audience":{"kind":"principals","principal_ids":[3]}}',
      'typing {"audience":{"kind":"net","net_id":5}}',
    ]);
  });
});

describe('a break (issue #3811)', () => {
  it('nothing is said for a message written and held back, until the next key after it', async () => {
    const p = page();
    p.again({ live: 'reconnecting' });
    await p.type(composer(), 'x');
    fireEvent.keyDown(composer(), { key: 'Enter' });
    await p.wait(10_000);
    expect(screen.getByRole('alert').textContent).toContain('Not sent yet.');
    p.again({ live: 'open' });
    await p.wait(10_000);
    expect(p.onSend).not.toHaveBeenCalled();
    expect(p.sent).toEqual([]);
    await p.type(composer(), 'xy');
    expect(p.sent).toEqual(['typing {}']);
  });

  it('nor for a reply', async () => {
    const chat = chatOf(message(40), message(41, { thread_root_id: 40, author_id: 4 }));
    const p = page({ chat });
    await p.wait(0);
    fireEvent.click(screen.getAllByRole('button', { name: /thread|replies|reply/i })[0] as HTMLElement);
    await p.wait(0);
    p.again({ chat, live: 'reconnecting' });
    await p.type(p.view.container.querySelector('.thread-view textarea') as HTMLElement, 'x');
    await p.wait(10_000);
    expect(p.sent).toEqual([]);
    p.again({ chat, live: 'open' });
    await p.wait(0);
    await p.type(p.view.container.querySelector('.thread-view textarea') as HTMLElement, 'xy');
    expect(p.sent).toEqual(['typing {"threadRootId":40}']);
  });

  it('nor for a reply that waits for its thread to be read', async () => {
    const chat = chatOf(message(40), message(41, { thread_root_id: 40, author_id: 4 }));
    const p = page({ chat });
    await p.wait(0);
    fireEvent.click(screen.getAllByRole('button', { name: /thread|replies|reply/i })[0] as HTMLElement);
    await p.wait(0);
    const box = () => p.view.container.querySelector('.thread-view textarea') as HTMLElement;
    await p.type(box(), 'x');
    // The first message left the window, and the thread has not been read.
    p.again({ chat: chatOf(message(41, { thread_root_id: 40, author_id: 4 })) });
    await p.type(box(), 'xy');
    expect(p.sent).toEqual(['typing {"threadRootId":40}', 'stopped {"threadRootId":40}']);
  });
});

describe('the setting', () => {
  it('stops sending, and still shows who is typing', async () => {
    render(<TypingSetting />);
    const box = screen.getByRole('checkbox', { name: 'Don\'t send typing indicators' });
    expect((box as HTMLInputElement).checked).toBe(false);
    fireEvent.click(box);
    expect((box as HTMLInputElement).checked).toBe(true);
    expect(typingOff()).toBe(true);
    const p = page();
    await p.type(composer(), 'x');
    await p.wait(10_000);
    expect(p.sent).toEqual([]);
    p.receive(3);
    expect(p.lines()).toEqual(['Ann is typing…']);
    fireEvent.click(box);
    await p.type(composer(), 'xy');
    expect(p.sent).toEqual(['typing {}']);
  });
});
