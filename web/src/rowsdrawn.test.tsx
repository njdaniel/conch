// Which message rows are drawn again, by counting them (issue #3817): none for
// a key typed in a message box, and for a change the rows that show it, at
// once. jsdom with fakes: no network, no browser.
import { useState } from 'react';
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import * as api from './api';
import { BlocksProvider, type Blocks } from './blocks';
import { Conversation } from './Conversation';
import { fake } from './dm/testkit';
import { DmTranscript } from './dm/DmTranscript';
import { editWindowMs } from './MessageEdit';
import type * as Menu from './MessageMenu';
import { ModerationScope } from './Moderation';
import type { ChannelMemberV1 } from './schema/channel';
import type { MessageV2 } from './schema/message';
import type { WhoAmIResponseV1 } from './schema/principal';
import { fileAttachmentPayloadSchema } from './schema/file';
import { reactionSummarySchema } from './schema/reaction';
import { forgetFileNames, rememberFileName } from './spoilerFiles';
import type { ChannelChat } from './state/messages';
import { TranslationProvider } from './translation/context';
import { item, rig, settle, type Rig } from './translation/fakes';
import type * as Translation from './translation/MessageTranslation';
import type { Person } from './useLiveChannel';

// Each channel row calls useMessageTranslation once when it is drawn, each
// direct message row useOpeners; the first notes its message, the second a 0.
const { drawn } = vi.hoisted(() => ({ drawn: [] as number[] }));
vi.mock('./translation/MessageTranslation', async (original) => {
  const real = await original<typeof Translation>();
  return { ...real, useMessageTranslation: (args: Parameters<typeof real.useMessageTranslation>[0]) => {
    drawn.push(args.message.id);
    return real.useMessageTranslation(args);
  } };
});
vi.mock('./MessageMenu', async (original) => {
  const real = await original<typeof Menu>();
  return { ...real, useOpeners: (...args: Parameters<typeof real.useOpeners>) => {
    if (args[2]?.skip === 'button') drawn.push(0);
    return real.useOpeners(...args);
  } };
});
const rows = () => [...new Set(drawn)].sort((a, b) => a - b);

const at = new Date(Date.now() - 60_000).toISOString();
const readerZone = process.env.TZ;
const bea = 3;
const cal = 4;
const by = (id: number, author: number, extra: Partial<MessageV2> = {}): MessageV2 => ({ schema: 'conch.message.v2', id, channel_id: 7, author_id: author, created_at: at, body: `text ${String(id)}`, ...extra });
const chatOf = (messages: readonly MessageV2[]): ChannelChat => ({ byId: new Map(messages.map((m) => [m.id, m])), pending: [], sentIds: new Set(), history: 'ready', older: 'idle', exhausted: true, trimmed: false, dropped: 0, nextLocalId: 3, edits: new Map(), final: new Set() });
const who = { id: 2, kind: 'human', name: 'ada' } as WhoAmIResponseV1;
const noBlocks: Blocks = { blocked: new Set(), list: [], loaded: true, block: () => Promise.resolve(true), unblock: () => Promise.resolve(true), signal: () => undefined };

interface Page {
  readonly chat: ChannelChat;
  readonly people: ReadonlyMap<number, Person>;
  readonly nets: ReadonlyMap<number, string>;
  readonly members: readonly ChannelMemberV1[];
  readonly blocks: Blocks;
  readonly openingMark: number | null;
  readonly highlightedId: number | null;
}
const first = (messages: readonly MessageV2[] = [by(1, bea), by(2, cal, { thread_root_id: 1 }), by(3, 2), by(4, bea)]): Page => ({
  chat: chatOf(messages),
  people: new Map<number, Person>([[2, { name: 'ada', kind: 'human' }], [bea, { name: 'bea', kind: 'human' }], [cal, { name: 'cal', kind: 'human' }]]),
  nets: new Map([[5, 'blue']]),
  members: [], blocks: noBlocks, openingMark: null, highlightedId: null,
});
const edited = () => undefined;

// Host gives the conversation what the page does: the draft is the page's, and
// the callbacks are new each time it is drawn.
let change: (next: (page: Page) => Page) => void;
function Host({ start, translator }: { readonly start: Page; readonly translator: Rig }) {
  const [page, setPage] = useState(start);
  const [draft, setDraft] = useState('');
  change = setPage;
  return (
    <TranslationProvider client={translator.client}>
      <BlocksProvider value={page.blocks}>
        <ModerationScope who={who} members={page.members} guest={false}>
          <Conversation
            channel="general" channelId={7} chat={page.chat} live="open" people={page.people} nets={page.nets} viewer={2}
            draft={draft} target={{ net: null, whisper: null, refusal: null, note: null }} monitored={new Set()}
            openingMark={page.openingMark} highlightedId={page.highlightedId}
            onDraft={(text) => { setDraft(text); }} onTarget={() => undefined} onSend={() => undefined} onReplySend={() => undefined}
            onRetrySend={() => undefined} onDismissSend={() => undefined} onLoadOlder={() => undefined} onReload={() => undefined}
            onBottom={() => undefined} onEdited={edited}
          />
        </ModerationScope>
      </BlocksProvider>
    </TranslationProvider>
  );
}

async function open(start = first()): Promise<Rig> {
  const translator = rig();
  await translator.client.start();
  translator.hub.hello();
  await settle();
  render(<Host start={start} translator={translator} />);
  await act(async () => { await settle(); });
  drawn.length = 0;
  return translator;
}

function row(id: number): HTMLElement {
  const found = screen.getByRole('log', { name: 'Messages' }).querySelector<HTMLElement>(`:scope > .messages > [data-message-id="${String(id)}"]`);
  if (found === null) throw new Error(`no row ${String(id)}`);
  return found;
}
const replace = (message: MessageV2) => (page: Page): Page => ({ ...page, chat: { ...page.chat, byId: new Map(page.chat.byId).set(message.id, message) } });
const choose = (id: number, name: string) => {
  fireEvent.click(within(row(id)).getByRole('button', { name: /^More actions for / }));
  fireEvent.click(within(row(id)).getByRole('menuitem', { name }));
};
const composer = () => screen.getByLabelText<HTMLTextAreaElement>(/^Message #general/);
const type = (box: HTMLTextAreaElement, text: string) => {
  fireEvent.change(box, { target: { value: text } });
  expect(box.value).toBe(text);
};

beforeEach(() => {
  window.sessionStorage.clear();
  HTMLElement.prototype.scrollIntoView = vi.fn();
  vi.spyOn(api, 'readReactions').mockImplementation((_channel, ids) => Promise.resolve({ ok: true, value: { summaries: ids.map((id) => ({ schema: reactionSummarySchema, channel_id: 7, message_id: id, as_of: at, reactions: [] })) } }));
  vi.spyOn(api, 'loadThread').mockResolvedValue({ ok: true, value: { messages: [by(1, bea), by(2, cal, { thread_root_id: 1 })] } });
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
  forgetFileNames();
  if (readerZone === undefined) delete process.env.TZ;
  else process.env.TZ = readerZone;
});

describe('a key in a message box draws no row', () => {
  it('in the channel', async () => {
    await open();
    type(composer(), 'h');
    type(composer(), 'he');
    expect(rows()).toEqual([]);
  });

  it('in a thread, where the channel and the thread both have rows', async () => {
    await open();
    choose(1, 'Reply');
    const box = await screen.findByLabelText<HTMLTextAreaElement>('Reply to bea');
    await act(async () => { await settle(); });
    drawn.length = 0;
    type(box, 'h');
    type(composer(), 'x');
    expect(rows()).toEqual([]);
  });

  it('in a direct message', async () => {
    render(<DmTranscript conversationId={12} api={fake().api} scope="https://a.example|3" viewer={3} draft="" onDraft={() => undefined} />);
    const box = await screen.findByRole<HTMLTextAreaElement>('textbox');
    await act(async () => { await settle(); });
    expect(drawn.length).toBeGreaterThan(0);
    drawn.length = 0;
    type(box, 'h');
    expect(drawn).toEqual([]);
  });
});

describe('a change draws the rows that show it, at once', () => {
  it('a received message: its own row, and its reactions when they are read', async () => {
    await open();
    act(() => { row(1).focus(); });
    drawn.length = 0;
    act(() => { change(replace(by(5, cal))); });
    expect(row(5).textContent).toContain('text 5');
    expect(row(5).textContent).toContain('Loading reactions…');
    await waitFor(() => { expect(row(5).textContent).not.toContain('Loading reactions…'); });
    expect(rows()).toEqual([5]);
  });

  it('a received message takes the tab stop from the newest one', async () => {
    await open();
    act(() => { change(replace(by(5, cal))); });
    await act(async () => { await settle(); });
    expect([row(4).tabIndex, row(5).tabIndex]).toEqual([-1, 0]);
    expect(rows()).toEqual([4, 5]);
  });

  const all = [1, 2, 3, 4];
  const cases: readonly { readonly name: string; readonly start?: Page; readonly change: (page: Page) => Page; readonly rows: readonly number[]; readonly shows: () => void }[] = [
    { name: 'an edit', change: replace(by(4, bea, { body: 'new words', edited_at: at })), rows: [4], shows: () => {
      expect(row(4).textContent).toContain('new words');
      expect(row(4).textContent).toContain('(edited)');
    } },
    { name: 'an edit of a message that a reply quotes', change: replace(by(1, bea, { body: 'new words', edited_at: at })), rows: [1, 2], shows: () => { expect(row(2).textContent).toContain('Replying to bea: new words'); } },
    { name: 'a removal', change: replace(by(3, 2, { body: 'Message removed', removed: true })), rows: [3], shows: () => { expect(row(3).classList.contains('removed')).toBe(true); } },
    { name: 'the Sent mark', change: (page) => ({ ...page, chat: { ...page.chat, sentIds: new Set([3]) } }), rows: [3], shows: () => { expect(row(3).querySelector('.state')?.textContent).toBe(' Sent'); } },
    { name: 'the last edit it may have', change: (page) => ({ ...page, chat: { ...page.chat, final: new Set([3]) } }), rows: [3], shows: () => {
      fireEvent.click(within(row(3)).getByRole('button', { name: /^More actions for / }));
      expect(within(row(3)).queryByRole('menuitem', { name: 'Edit' })).toBeNull();
    } },
    { name: 'a name', change: (page) => ({ ...page, people: new Map(page.people).set(bea, { name: 'beatrice', kind: 'human' }) }), rows: all, shows: () => {
      expect(row(4).querySelector('.author')?.textContent).toBe('beatrice');
      expect(row(2).textContent).toContain('Replying to beatrice');
    } },
    { name: 'a role', change: (page) => ({ ...page, people: new Map(page.people).set(bea, { name: 'bea', kind: 'agent' }) }), rows: all, shows: () => { expect(row(4).querySelector('.msg-head')?.textContent).toContain('agent'); } },
    { name: 'the name of a net', start: first([by(1, bea, { audience: { kind: 'net', net_id: 5 } })]), change: (page) => ({ ...page, nets: new Map([[5, 'green']]) }), rows: [1], shows: () => { expect(row(1).querySelector('.audience')?.textContent).toContain('net green'); } },
    { name: 'the first unread line, which takes its message out of a run', start: first([by(1, bea), by(2, bea), by(3, bea)]), change: (page) => ({ ...page, openingMark: 2 }), rows: [3], shows: () => {
      expect(row(3).previousElementSibling?.textContent).toBe('New messages');
      expect(row(3).classList.contains('cont')).toBe(false);
    } },
    { name: 'a block', change: (page) => ({ ...page, blocks: { ...noBlocks, blocked: new Set([cal]) } }), rows: [], shows: () => { expect(row(2).textContent).toContain('Blocked message'); } },
    { name: 'the right to remove', change: (page) => ({ ...page, members: [{ principal_id: 2, name: 'ada', kind: 'human', created_at: at, manages: true }] }), rows: all, shows: () => {
      fireEvent.click(within(row(4)).getByRole('button', { name: /^More actions for / }));
      expect(within(row(4)).getByRole('menuitem', { name: 'Remove message' })).toBeTruthy();
    } },
    { name: 'a linked message', change: (page) => ({ ...page, highlightedId: 3 }), rows: [3, 4], shows: () => {
      expect(row(3).classList.contains('message-linked')).toBe(true);
      expect(document.activeElement).toBe(row(3));
    } },
  ];
  it.each(cases)('$name', async ({ start, change: next, rows: expected, shows }) => {
    await open(start);
    act(() => { change(next); });
    expect(rows()).toEqual(expected);
    shows();
  });

  it('blocking a root updates its quote without redrawing unrelated rows', async () => {
    await open();
    act(() => { change((page) => ({ ...page, blocks: { ...noBlocks, blocked: new Set([bea]) } })); });
    expect(rows()).toEqual([2]);
    expect(row(2).textContent).toContain('Replying to a blocked message');
    for (const id of [1, 4]) expect(within(row(id)).getByText('Blocked message')).toBeTruthy();
  });

  it('Show redraws only the revealed message and its quote', async () => {
    await open({ ...first(), blocks: { ...noBlocks, blocked: new Set([bea]) } });
    fireEvent.click(within(row(1)).getByRole('button', { name: 'Show' }));
    expect(rows()).toEqual([1, 2]);
    expect(row(2).textContent).toContain('Replying to bea: text 1');
    expect(within(row(4)).getByText('Blocked message')).toBeTruthy();
  });

  it('a picture', async () => {
    const read = vi.spyOn(api, 'fetchAvatar').mockResolvedValue({ ok: false, failure: 'unavailable' });
    await open();
    act(() => { change((page) => ({ ...page, people: new Map(page.people).set(bea, { name: 'bea', kind: 'human', avatar: 'a'.repeat(64) }) })); });
    await waitFor(() => { expect(read).toHaveBeenCalled(); });
    expect(rows()).toEqual(all);
  });

  it('a reaction from someone else, and one of the viewer before the server answers', async () => {
    let frame: (event: api.ReactionEvent) => void = () => undefined;
    vi.spyOn(api, 'watchReactions').mockImplementation((_channel, _id, receive) => { frame = receive; return () => undefined; });
    vi.spyOn(api, 'writeReaction').mockReturnValue(new Promise(() => undefined));
    await open();
    act(() => { frame({ kind: 'summary', summary: { schema: reactionSummarySchema, channel_id: 7, message_id: 3, as_of: new Date().toISOString(), reactions: [{ emoji: '👍', count: 1, me: false }] } }); });
    const chip = within(row(3)).getByRole('button', { name: 'thumbs up: 1 reaction' });
    fireEvent.click(chip);
    expect(row(3).querySelector('.reactions')?.textContent).toContain('👍 2 ✓');
    expect(row(3).textContent).toContain('Saving reaction…');
    expect(rows()).toEqual([3]);
  });

  it('a translation', async () => {
    const { client, api: port, hub } = await open();
    await act(async () => {
      client.translate({ kind: 'channel', channel: 'general', channelId: 7 }, 4, Date.parse(at));
      await settle();
    });
    act(() => { hub.ready(item(port.last(), 4, { revision: Date.parse(at) })); });
    expect(row(4).textContent).toContain('Hello friends');
    expect(rows()).toEqual([4]);
  });

  it('a file name that a body and a quote of it show', async () => {
    const image = by(1, bea, { body: 'SPOILER_a, b.png', payload: { schema: fileAttachmentPayloadSchema, data: { file_ids: [9] } } });
    await open(first([image, by(2, cal, { thread_root_id: 1 }), by(3, 2)]));
    expect(row(2).textContent).toContain('SPOILER_a, b.png');
    act(() => { rememberFileName(9, 'SPOILER_a, b.png'); });
    expect(row(2).textContent).toContain('Replying to bea: a, b.png');
    expect(row(1).querySelector('.body')?.textContent).not.toContain('SPOILER_');
    expect(rows()).toEqual([1, 2]);
  });

  it('the open thread: the row it is under and the reply that opened it', async () => {
    await open();
    fireEvent.click(within(row(2)).getByRole('button', { name: /^Open thread for / }));
    expect(row(1).querySelector('.thread-slot')).not.toBeNull();
    expect(row(2).querySelector<HTMLElement>('.message-action')?.hidden).toBe(true);
    await act(async () => { await settle(); });
    expect(rows()).toEqual([1, 2]);
  });

  it('the focus: the row that gets the tab stop and the one that had it', async () => {
    await open();
    act(() => { row(1).focus(); });
    expect([row(1).tabIndex, row(4).tabIndex]).toEqual([0, -1]);
    expect(within(row(1)).getByRole('button', { name: /^More actions for / }).tabIndex).toBe(0);
    expect(within(row(4)).getByRole('button', { name: /^More actions for / }).tabIndex).toBe(-1);
    expect(rows()).toEqual([1, 4]);
  });

  it('the editor, its text, and its end', async () => {
    await open();
    choose(3, 'Edit');
    const box = within(row(3)).getByRole<HTMLTextAreaElement>('textbox');
    act(() => { row(3).focus(); });
    drawn.length = 0;
    type(box, 'other words');
    fireEvent.keyDown(box, { key: 'Escape' });
    expect(row(3).querySelector('textarea')).toBeNull();
    expect(rows()).toEqual([3]);
  });

  it('the end of the time to edit', async () => {
    const end = new Date(2026, 10, 20, 12, 0).getTime();
    const written = new Date(end - editWindowMs).toISOString();
    vi.useFakeTimers({ toFake: ['Date', 'setTimeout', 'clearTimeout'], now: end - 1000 });
    await open(first([by(1, bea, { created_at: written }), by(3, 2, { created_at: written }), by(4, bea, { created_at: written })]));
    act(() => { vi.advanceTimersByTime(2000); });
    expect(rows()).toEqual([3]);
    fireEvent.click(within(row(3)).getByRole('button', { name: /^More actions for / }));
    expect(within(row(3)).queryByRole('menuitem', { name: 'Edit' })).toBeNull();
  });

  it('the day, which the edited marker names once it is over', async () => {
    const evening = new Date(2026, 10, 20, 23, 50);
    vi.useFakeTimers({ toFake: ['Date'], now: evening });
    await open(first([by(1, bea, { created_at: evening.toISOString(), edited_at: evening.toISOString() })]));
    const words = () => row(1).querySelector('.edited-marker')?.getAttribute('aria-label');
    expect(words()).toBe('Edited at 23:50');
    vi.setSystemTime(new Date(2026, 10, 21, 0, 10));
    type(composer(), 'h');
    expect(words()).toMatch(/2026.*23:50$/);
  });

  it('the reader zone: times, separators and today move without losing a draft or drawing for the same zone', async () => {
    const beforeMidnight = '2026-12-31T23:59:00.000Z';
    const afterMidnight = '2027-01-01T00:01:00.000Z';
    vi.useFakeTimers({ toFake: ['Date'], now: new Date('2027-01-01T00:10:00.000Z') });
    process.env.TZ = 'UTC';
    await open(first([by(1, bea, { created_at: beforeMidnight, edited_at: beforeMidnight }), by(2, bea, { created_at: afterMidnight })]));
    const box = composer();
    type(box, 'half typed');
    const days = () => within(screen.getByRole('log', { name: 'Messages' })).getAllByRole('separator').map((day) => day.textContent);
    expect(days()).toEqual(['Dec 31, 2026', 'Jan 1, 2027']);
    expect(row(1).querySelector('.edited-marker')?.getAttribute('aria-label')).toBe('Edited at Dec 31, 2026, 23:59');

    drawn.length = 0;
    fireEvent.focus(window);
    expect(rows()).toEqual([]);
    process.env.TZ = 'America/Los_Angeles';
    fireEvent.focus(window);

    expect(row(1).querySelector('.msg-head time')?.textContent).toBe('15:59');
    expect(row(2).querySelector('.msg-head time')?.textContent).toBe('16:01');
    expect(days()).toEqual(['Dec 31, 2026']);
    expect(row(2).classList.contains('cont')).toBe(true);
    expect(row(1).querySelector('.edited-marker')?.getAttribute('aria-label')).toBe('Edited at 15:59');
    expect(composer()).toBe(box);
    expect(box.value).toBe('half typed');
    expect(rows()).toEqual([1, 2]);
  });
});
