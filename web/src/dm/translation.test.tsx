// Translation in a direct conversation (issue #2838, docs/design/
// chat-translation.md §6.3): the menu of the other person's messages, what
// stays the author's own, what is asked of the server and when, and that
// without a provider the transcript is what it was. jsdom with fakes.
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { platform } from '../platform';
import type { DMMessageV1, ListDMMessagesResponseV1 } from '../schema/generated';
import { TranslationProvider } from '../translation/context';
import { item, rig, settle, type Rig } from '../translation/fakes';
import type { DmApi } from './api';
import { DmTranscript } from './DmTranscript';
import { fake, me, peerMessage, type Fake } from './testkit';

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const conversation = 12;
const spanish = 'Hola amiga, ¿qué tal la reunión?';
const message = (id: number, extra: Partial<DMMessageV1> = {}): DMMessageV1 => {
  const base = peerMessage();
  delete base.file_ids;
  delete base.edited_at;
  return { ...base, id, conversation_id: conversation, body: spanish, revision: id, ...extra };
};
const incoming = message(1);
const own = message(2, { author_id: me, body: 'Muy bien, gracias' });

async function mount(messages: readonly DMMessageV1[], setup?: Parameters<typeof rig>[0]): Promise<{ readonly r: Rig; readonly f: Fake; readonly draw: (enabled: boolean) => void }> {
  const r = rig(setup);
  await r.client.start();
  r.hub.hello();
  await settle();
  const history: ListDMMessagesResponseV1 = { order: 'desc', messages: [...messages].reverse() };
  const f = fake({ history: vi.fn<DmApi['history']>().mockResolvedValue({ ok: true, value: history }) });
  const view = (enabled: boolean) => (
    <TranslationProvider client={r.client}>
      <DmTranscript conversationId={conversation} api={f.api} scope="https://a.example|3" viewer={me} draft="" onDraft={() => undefined} enabled={enabled} />
    </TranslationProvider>
  );
  const { rerender } = render(view(true));
  await screen.findByRole('log', { name: 'Messages' });
  return { r, f, draw: (enabled) => { rerender(view(enabled)); } };
}

const row = (id: number): HTMLElement => {
  const el = document.querySelector<HTMLElement>(`[data-message="dm:${String(conversation)}:${String(id)}"]`);
  if (el === null) throw new Error(`no row ${String(id)}`);
  return el;
};
const labels = (id: number): string[] => {
  fireEvent.click(within(row(id)).getByRole('button', { name: /^More actions for / }));
  const names = screen.getAllByRole('menuitem').map((i) => i.textContent);
  fireEvent.keyDown(screen.getByRole('menu'), { key: 'Escape' });
  return names;
};
const choose = (id: number, name: string) => {
  fireEvent.click(within(row(id)).getByRole('button', { name: /^More actions for / }));
  fireEvent.click(screen.getByRole('menuitem', { name }));
};

describe('the menu of a direct message', () => {
  it('on an incoming one has the translation items and Copy, never Edit or Remove; one\'s own keeps exactly Edit and Remove', async () => {
    await mount([incoming, own]);
    expect(labels(1)).toEqual(['Translate', 'Translate to…', 'Copy text']);
    expect(within(row(1)).getByRole('button', { name: /^More actions for Grace's message from / })).toBeTruthy();
    expect(labels(2)).toEqual(['Edit', 'Remove']);
    expect(within(row(2)).getByRole('button', { name: /^More actions for your message from / })).toBeTruthy();
  });

  it('is not there on a removed message, nor on one without text', async () => {
    await mount([message(1, { removed: true, body: 'gone' }), message(2, { body: '', file_ids: [1] })]);
    expect(screen.queryByRole('button', { name: /^More actions/ })).toBeNull();
  });

  it.each<readonly [string, NonNullable<Parameters<typeof rig>[0]>]>([
    ['no provider', (api) => { api.settingsAnswer = { ok: false, failure: 'unavailable' }; }],
    ['the server\'s switch off', (api) => { if (api.settingsAnswer.ok) api.settingsAnswer = { ok: true, value: { ...api.settingsAnswer.value, enabled: false } }; }],
  ])('with %s is as before: none on an incoming message, and nothing is asked', async (_name, setup) => {
    const { r } = await mount([incoming, own], setup);
    expect(within(row(1)).queryByRole('button')).toBeNull();
    expect(row(1).classList.contains('has-actions')).toBe(false);
    fireEvent.contextMenu(row(1));
    expect(screen.queryByRole('menu')).toBeNull();
    expect(labels(2)).toEqual(['Edit', 'Remove']);
    expect(document.querySelector('.translation-note, .translation-line, .chat-sheet')).toBeNull();
    expect(r.api.sent).toEqual([]);
  });
});

describe('translating a direct message', () => {
  it('asks for it in its conversation, shows the translation, and copies what is shown or the original', async () => {
    const copy = vi.spyOn(platform.services, 'copyText').mockResolvedValue();
    const { r } = await mount([incoming, own]);
    choose(1, 'Translate');
    await act(settle);
    expect(r.api.last()).toMatchObject({ place: { kind: 'dm', conversationId: conversation }, request: { message_ids: [1], mode: 'explicit' } });
    expect(within(row(1)).getByText('Translating…')).toBeTruthy();
    expect(within(row(1)).getByText(spanish)).toBeTruthy();

    act(() => { r.hub.ready(item(r.api.last(), 1, { revision: Date.parse(incoming.created_at) })); });
    expect(within(row(1)).getByText('Hello friends').closest('[lang]')?.getAttribute('lang')).toBe('en');
    expect(within(row(1)).getByText('Translated from Spanish')).toBeTruthy();
    expect(within(row(1)).getByRole('status').textContent).toBe('Translation ready');
    expect(labels(1)).toEqual(['Show original', 'Translate to…', 'Copy text', 'Copy original']);

    choose(1, 'Copy text');
    await act(settle);
    expect(copy).toHaveBeenLastCalledWith('Hello friends');
    choose(1, 'Copy original');
    await act(settle);
    expect(copy).toHaveBeenLastCalledWith(spanish);
    expect(within(row(1)).getByRole('status').textContent).toBe('Original copied.');

    fireEvent.click(within(row(1)).getByRole('button', { name: /^Show original of Grace's message from / }));
    expect(within(row(1)).getByText(spanish).getAttribute('lang')).toBe('es');
  });

  it('is dropped when the message is edited or removed', async () => {
    const { r, f } = await mount([incoming]);
    choose(1, 'Translate');
    await act(settle);
    act(() => { r.hub.ready(item(r.api.last(), 1, { revision: Date.parse(incoming.created_at) })); });
    expect(within(row(1)).getByText('Hello friends')).toBeTruthy();
    act(() => { f.frames({ type: 'message', message: message(1, { revision: 9, removed: true, body: 'Message removed by author.' }) }); });
    expect(screen.queryByText('Hello friends')).toBeNull();
    expect(r.client.getSnapshot().entries.size).toBe(0);
  });

  it('happens by itself in auto mode, for incoming messages only', async () => {
    const { r } = await mount([incoming, own], (api) => { api.prefsAnswer = { auto: true, target: 'en', disclosure_ack_provider_id: 'p1' }; });
    act(() => { r.clock.advance(100); });
    await act(settle);
    expect(r.api.sent.map((s) => [s.place, s.request.message_ids, s.request.mode])).toEqual([[{ kind: 'dm', conversationId: conversation }, [1], 'auto']]);
    expect(within(row(1)).getByText('Translating…')).toBeTruthy();
    expect(within(row(2)).queryByText('Translating…')).toBeNull();
  });

  it('says once that translation is off there', async () => {
    const { r } = await mount([incoming, message(3)], (api) => {
      api.answer = (s) => ({ ok: true, value: { translations: s.request.message_ids.map((id) => item(s, id, { state: 'translation_off', revision: Date.parse(incoming.created_at) })) } });
    });
    choose(1, 'Translate');
    await act(settle);
    expect(r.api.sent).toHaveLength(1);
    expect(screen.getAllByText('Translation is off in this conversation')).toHaveLength(1);
    expect(screen.queryByRole('button', { name: /^More actions/ })).toBeNull();
  });

  // The server translates nothing while direct messages are off: the menu
  // goes, and an answer already on its way finds nothing to land on.
  it('ends when direct messages go off, and is offered again when they are back', async () => {
    const { r, draw } = await mount([incoming]);
    choose(1, 'Translate');
    await act(settle);
    const asked = r.api.last();
    draw(false);
    expect(within(row(1)).queryByText('Translating…')).toBeNull();
    expect(within(row(1)).queryByRole('button')).toBeNull();
    act(() => { r.hub.ready(item(asked, 1, { revision: Date.parse(incoming.created_at) })); });
    act(() => { r.clock.advance(120_000); });
    await act(settle);
    expect(screen.queryByText('Hello friends')).toBeNull();
    expect(r.api.sent).toHaveLength(1);
    draw(true);
    expect(labels(1)).toEqual(['Translate', 'Translate to…', 'Copy text']);
  });

  // The server answers translation_off while direct messages are off, which
  // the page may learn later. The note goes with them.
  it('is offered again when direct messages are back, after the server said it was off', async () => {
    const { r, draw } = await mount([incoming], (api) => {
      api.answer = (s) => ({ ok: true, value: { translations: s.request.message_ids.map((id) => item(s, id, { state: 'translation_off', revision: Date.parse(incoming.created_at) })) } });
    });
    choose(1, 'Translate');
    await act(settle);
    expect(screen.getByText('Translation is off in this conversation')).toBeTruthy();
    draw(false);
    draw(true);
    expect(screen.queryByText('Translation is off in this conversation')).toBeNull();
    expect(labels(1)).toEqual(['Translate', 'Translate to…', 'Copy text']);
    expect(r.api.sent).toHaveLength(1);
  });
});
