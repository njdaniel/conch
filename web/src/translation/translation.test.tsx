// Chat translation as a channel message draws it (issue #2837,
// docs/design/chat-translation.md §4.2, §6.2-§6.4): each state, lang and
// dir, accessible names, the menu's items, Copy, the no-link render path for
// translated text, spoilers, resets, the scroll anchor and the settings
// section. jsdom with fakes: no network, no browser, no conchd.
import { StrictMode, useRef } from 'react';
import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { Conversation, Message } from '../Conversation';
import { placeChatMenu } from '../MessageMenu';
import { platform } from '../platform';
import type { MessageV2 } from '../schema/message';
import type { MessageTranslationV1, TranslationState } from '../schema/generated';
import type { ChannelChat } from '../state/messages';
import type { Person } from '../useLiveChannel';
import { OpenTranslationSettings } from '../joiningSettings';
import { TranslationProvider, useTranslationRow } from './context';
import { keyOf, placeKey } from './client';
import { createdAt, FakeApi, FakeHub, general, item, ManualClock, revision, rig, settingsFor, settle, type Rig } from './fakes';
import { TranslationSettings } from './TranslationSettings';
import { TranslationNotes } from './ConversationNotes';
import { later } from '../dm/testkit';
import { held, pressTwice } from '../pressTwice.testing';

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

const people = new Map<number, Person>([[2, { name: 'ada', kind: 'human' }], [3, { name: 'me', kind: 'human' }]]);
const by = (id: number, extra: Partial<MessageV2> = {}): MessageV2 => ({ schema: 'conch.message.v2', id, channel_id: 7, author_id: 2, created_at: createdAt, body: 'Hola amigos, ¿qué tal la reunión?', ...extra });

async function shown(message: MessageV2, setup?: Parameters<typeof rig>[0]): Promise<Rig> {
  const r = rig(setup);
  await r.client.start();
  r.hub.hello();
  await settle();
  render(
    <TranslationProvider client={r.client}>
      <ol>
        <Message message={message} people={people} nets={new Map()} viewer={3} channel="general" sent={false} cont={false} />
      </ol>
    </TranslationProvider>,
  );
  return r;
}

function openMenu() {
  fireEvent.click(screen.getByRole('button', { name: /^More actions for ada's message/ }));
  return screen.getByRole('menu');
}

function menuItems(): string[] {
  const menu = openMenu();
  const names = within(menu).getAllByRole('menuitem').map((el) => el.textContent);
  fireEvent.keyDown(menu, { key: 'Escape' });
  return names;
}

async function answered(r: Rig, extra: Partial<MessageTranslationV1>, explicit = true) {
  if (explicit) {
    act(() => { r.client.translate(general, 1, Date.parse(createdAt)); });
  }
  await act(async () => { await settle(); });
  act(() => { r.hub.ready(item(r.api.last(), 1, extra)); });
}

describe('with no provider', () => {
  it('draws the message exactly as before: no line, no translation items', async () => {
    await shown(by(1), (api) => { api.settingsAnswer = { ok: false, failure: 'unavailable' }; });
    expect(menuItems()).toEqual(['Copy link', 'Copy text']);
    expect(document.querySelector('.translation-line')).toBeNull();
    expect(document.querySelector('[lang]')).toBeNull();
  });
});

describe('each state (design §6.2)', () => {
  it('pending: the original stays, with "Translating…" under it', async () => {
    await shown(by(1));
    fireEvent.click(within(openMenu()).getByRole('menuitem', { name: 'Translate' }));
    await act(async () => { await settle(); });
    expect(screen.getByText('Hola amigos, ¿qué tal la reunión?')).toBeTruthy();
    expect(screen.getByText('Translating…')).toBeTruthy();
  });

  it('translated: the translation, told apart by text, with Show original', async () => {
    const r = await shown(by(1));
    await answered(r, {});
    expect(screen.getByText('Hello friends')).toBeTruthy();
    expect(screen.queryByText('Hola amigos, ¿qué tal la reunión?')).toBeNull();
    expect(screen.getByText('Translated from Spanish')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: /^Show original of ada's message/ }));
    expect(screen.getByText('Hola amigos, ¿qué tal la reunión?')).toBeTruthy();
    expect(screen.getByText('Spanish')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: /^Show translation of ada's message/ }));
    expect(screen.getByText('Hello friends')).toBeTruthy();
  });

  const quiet: readonly TranslationState[] = ['same_language', 'uncertain', 'no_text', 'failed', 'unsupported_language', 'not_translatable'];
  it.each(quiet)('auto, %s: the original as written, no indicator', async (state) => {
    const r = await shown(by(1), (api) => { api.prefsAnswer = { auto: true, target: 'en', disclosure_ack_provider_id: 'p1' }; });
    r.clock.advance(100);
    await act(async () => { await settle(); });
    expect(r.api.last().request.mode).toBe('auto');
    act(() => { r.hub.ready(item(r.api.last(), 1, { state, ...(state === 'uncertain' ? { source_lang: 'es', confidence: 40 } : {}) })); });
    expect(screen.getByText('Hola amigos, ¿qué tal la reunión?')).toBeTruthy();
    expect(document.querySelector('.translation-line')).toBeNull();
  });

  const explicitLines: readonly [TranslationState, string | RegExp][] = [
    ['same_language', 'Looks like it\'s already in English'],
    ['failed', "Couldn't translate"],
    ['rate_limited', 'Too many translations right now'],
    ['unsupported_language', "Can't translate from Spanish"],
    ['not_translatable', "Can't translate this message"],
    ['no_text', "There's no text to translate"],
    ['limit_reached', /^Translation limit reached, resets at \d\d:\d\d$/],
    ['remote_not_allowed', "Translation for private conversations isn't enabled here"],
  ];
  it.each(explicitLines)('explicit, %s: the original and one honest line', async (state, line) => {
    const r = await shown(by(1));
    await answered(r, { state });
    expect(screen.getByText('Hola amigos, ¿qué tal la reunión?')).toBeTruthy();
    const what = document.querySelector('.translation-line .translation-what') ?? document.querySelector('.translation-line');
    if (typeof line === 'string') expect(what?.textContent).toBe(line);
    else expect(what?.textContent).toMatch(line);
  });

  it('explicit, already in the target: Translate to… opens the language sheet', async () => {
    const r = await shown(by(1));
    await answered(r, { state: 'same_language' });
    fireEvent.click(screen.getByRole('button', { name: /^Translate ada's message, .* to another language$/ }));
    const sheet = screen.getByRole('dialog', { name: 'Translate to…' });
    fireEvent.change(within(sheet).getByLabelText('Find a language'), { target: { value: 'fre' } });
    fireEvent.click(within(sheet).getByRole('button', { name: 'French' }));
    await act(async () => { await settle(); });
    expect(r.api.last().request).toMatchObject({ target: 'fr', mode: 'explicit', message_ids: [1] });
  });

  it('explicit failure: Retry is offered once retry_after_ms has passed, and sends retry', async () => {
    const r = await shown(by(1));
    await answered(r, { state: 'failed', retry_after_ms: 5_000 });
    expect(screen.getByRole<HTMLButtonElement>('button', { name: /^Retry translating ada's message/ }).disabled).toBe(true);
    act(() => { r.clock.advance(6_000); });
    expect(screen.getByRole<HTMLButtonElement>('button', { name: /^Retry translating/ }).disabled).toBe(false);
    fireEvent.click(screen.getByRole('button', { name: /^Retry translating/ }));
    await act(async () => { await settle(); });
    expect(r.api.last().request.retry).toBe(true);
  });

  it('off in this channel: no translation items, and the conversation says so', async () => {
    const r = await shown(by(1));
    await answered(r, { state: 'translation_off' });
    expect(menuItems()).toEqual(['Copy link', 'Copy text']);
  });

  it('access lost while pending: nothing is shown, then or later', async () => {
    const r = await shown(by(1));
    await answered(r, { state: 'not_found' });
    expect(document.querySelector('.translation-line')).toBeNull();
    expect(screen.queryByText('Hello friends')).toBeNull();
  });

  it('removed: a tombstone only; the translation is dropped', async () => {
    const r = rig();
    await r.client.start();
    await settle();
    const { rerender } = render(<TranslationProvider client={r.client}><ol><Message message={by(1)} people={people} nets={new Map()} viewer={3} channel="general" sent={false} cont={false} /></ol></TranslationProvider>);
    await answered(r, {});
    expect(screen.getByText('Hello friends')).toBeTruthy();
    rerender(<TranslationProvider client={r.client}><ol><Message message={by(1, { removed: true, body: '' })} people={people} nets={new Map()} viewer={3} channel="general" sent={false} cont={false} /></ol></TranslationProvider>);
    expect(screen.queryByText('Hello friends')).toBeNull();
    expect(r.client.getSnapshot().entries.size).toBe(0);
  });

  it('edited after translation: the old translation is dropped and the new text asked for', async () => {
    const r = rig();
    await r.client.start();
    await settle();
    const { rerender } = render(<TranslationProvider client={r.client}><ol><Message message={by(1)} people={people} nets={new Map()} viewer={3} channel="general" sent={false} cont={false} /></ol></TranslationProvider>);
    await answered(r, {});
    const editedAt = '2026-12-13T10:05:00.000Z';
    rerender(<TranslationProvider client={r.client}><ol><Message message={by(1, { body: 'Hola de nuevo', edited_at: editedAt })} people={people} nets={new Map()} viewer={3} channel="general" sent={false} cont={false} /></ol></TranslationProvider>);
    await act(async () => { await settle(); });
    expect(screen.queryByText('Hello friends')).toBeNull();
    expect(screen.getByText('Hola de nuevo')).toBeTruthy();
    expect(r.api.sent).toHaveLength(2);
    expect(r.client.getSnapshot().entries.get('channel:7:1')?.revision).toBe(Date.parse(editedAt));
  });

  it('a reset clears a shown translation and a pending one', async () => {
    const r = await shown(by(1));
    await answered(r, {});
    expect(screen.getByText('Hello friends')).toBeTruthy();
    act(() => { r.hub.reset('server', 'off'); });
    await act(async () => { await settle(); });
    expect(screen.queryByText('Hello friends')).toBeNull();
    expect(screen.getByText('Hola amigos, ¿qué tal la reunión?')).toBeTruthy();
    expect(document.querySelector('.translation-line')).toBeNull();
  });
});

describe('the ways to the settings section (issue #2863, design §5.2)', () => {
  async function linked(state: Partial<MessageTranslationV1>) {
    const r = rig();
    const open = vi.fn();
    await r.client.start();
    r.hub.hello();
    await settle();
    render(
      <OpenTranslationSettings.Provider value={open}>
        <TranslationProvider client={r.client}>
          <ol><Message message={by(1)} people={people} nets={new Map()} viewer={3} channel="general" sent={false} cont={false} /></ol>
        </TranslationProvider>
      </OpenTranslationSettings.Provider>,
    );
    await answered(r, state);
    return open;
  }

  it('About translation, on a translated message, whichever text is shown', async () => {
    const open = await linked({});
    const about = () => screen.getByRole('button', { name: 'About translation' });
    fireEvent.click(about());
    expect(open).toHaveBeenLastCalledWith(about());
    fireEvent.click(screen.getByRole('button', { name: /^Show original/ }));
    fireEvent.click(about());
    expect(open).toHaveBeenCalledTimes(2);
  });

  it('Translation settings, where private conversations are not translated', async () => {
    const open = await linked({ state: 'remote_not_allowed' });
    expect(document.querySelector('.translation-line')?.textContent).toBe("Translation for private conversations isn't enabled here · Translation settings");
    const link = screen.getByRole('button', { name: 'Translation settings' });
    fireEvent.click(link);
    expect(open).toHaveBeenCalledWith(link);
    expect(screen.queryByRole('button', { name: 'About translation' })).toBeNull();
  });

  it.each<TranslationState>(['same_language', 'failed', 'limit_reached'])('neither, on a message that is not translated (%s)', async (state) => {
    await linked({ state });
    expect(screen.queryByRole('button', { name: /^(About translation|Translation settings)$/ })).toBeNull();
  });

  it('neither, where nothing can open the settings', async () => {
    await answered(await shown(by(1)), {});
    expect(screen.queryByRole('button', { name: 'About translation' })).toBeNull();
  });
});

describe('lang, dir and accessible names (design §6.4)', () => {
  it('the translation carries the target tag and dir=auto; the original its detected source', async () => {
    const r = await shown(by(1));
    await answered(r, {});
    const body = document.querySelector('.translated-body');
    expect(body?.getAttribute('lang')).toBe('en');
    expect(body?.getAttribute('dir')).toBe('auto');
    // The translation is named for a screen reader, outside its text: a
    // copy of the message copies only the message.
    expect(body?.getAttribute('role')).toBe('group');
    expect(body?.getAttribute('aria-label')).toBe('Translated from Spanish');
    expect(body?.textContent).toBe('Hello friends');
    fireEvent.click(screen.getByRole('button', { name: /^Show original of ada's message, \d\d:\d\d$/ }));
    const original = document.querySelector('.original-body');
    expect(original?.getAttribute('lang')).toBe('es');
    expect(original?.getAttribute('dir')).toBe('auto');
  });

  it('a right-to-left translation lays itself out (dir=auto)', async () => {
    const r = await shown(by(1));
    act(() => { r.client.translate(general, 1, Date.parse(createdAt), 'ar'); });
    await act(async () => { await settle(); });
    act(() => { r.hub.ready(item(r.api.last(), 1, { parts: [{ kind: 'text', text: 'مرحبا يا أصدقاء' }] })); });
    const body = document.querySelector('.translated-body');
    expect(body?.getAttribute('lang')).toBe('ar');
    expect(body?.getAttribute('dir')).toBe('auto');
  });

  it("an explicit outcome is said once in the row's own polite status line, with no live region of its own", async () => {
    const r = rig();
    await r.client.start();
    await settle();
    render(<TranslationProvider client={r.client}><ol><Message message={by(1)} people={people} nets={new Map()} viewer={3} channel="general" sent={false} cont={false} /></ol></TranslationProvider>);
    await answered(r, {});
    const row = document.querySelector('li[data-message-id="1"]');
    if (row === null) throw new Error('no row');
    expect(within(row as HTMLElement).getByRole('status').textContent).toBe('Translation ready');
    expect(document.querySelectorAll('[aria-live]')).toHaveLength(0);
  });
});

describe('the message menu (design §6.3)', () => {
  it('offers Translate and Translate to…, then Show original, Show translation and Copy original', async () => {
    const r = await shown(by(1));
    expect(menuItems()).toEqual(['Translate', 'Translate to…', 'Copy link', 'Copy text']);
    await answered(r, {});
    expect(menuItems()).toEqual(['Show original', 'Translate to…', 'Copy link', 'Copy text', 'Copy original']);
    fireEvent.click(within(openMenu()).getByRole('menuitem', { name: 'Show original' }));
    expect(menuItems()).toEqual(['Show translation', 'Translate to…', 'Copy link', 'Copy text']);
  });

  it('Copy text copies what is shown; Copy original the original', async () => {
    const copy = vi.spyOn(platform.services, 'copyText').mockResolvedValue();
    const r = await shown(by(1));
    await answered(r, {});
    fireEvent.click(within(openMenu()).getByRole('menuitem', { name: 'Copy text' }));
    await act(async () => { await settle(); });
    expect(copy).toHaveBeenLastCalledWith('Hello friends');
    fireEvent.click(within(openMenu()).getByRole('menuitem', { name: 'Copy original' }));
    await act(async () => { await settle(); });
    expect(copy).toHaveBeenLastCalledWith('Hola amigos, ¿qué tal la reunión?');
    expect(screen.getByText('Original copied.')).toBeTruthy();
  });

  it('keeps focus on the same item when a translation changes the items while open', async () => {
    const r = await shown(by(1));
    act(() => { r.client.translate(general, 1, Date.parse(createdAt)); });
    await act(async () => { await settle(); });
    const menu = openMenu();
    // Pending: no Translate; Translate to… is first.
    expect(document.activeElement?.textContent).toBe('Translate to…');
    fireEvent.keyDown(menu, { key: 'ArrowDown' });
    expect(document.activeElement?.textContent).toBe('Copy link');
    act(() => { r.hub.ready(item(r.api.last(), 1)); });
    // Show original arrived above it; focus stays on Copy link.
    expect(within(screen.getByRole('menu')).getAllByRole('menuitem').map((el) => el.textContent)).toEqual(['Show original', 'Translate to…', 'Copy link', 'Copy text', 'Copy original']);
    expect(document.activeElement?.textContent).toBe('Copy link');
  });

  it('a translate request is made only from the reader: own messages are never auto-translated', async () => {
    const r = await shown(by(1, { author_id: 3 }), (api) => { api.prefsAnswer = { auto: true, target: 'en', disclosure_ack_provider_id: 'p1' }; });
    r.clock.advance(100);
    await act(async () => { await settle(); });
    expect(r.api.sent).toEqual([]);
  });
});

describe('the no-link render path for translated text (design §4.2)', () => {
  it('a text part with https://… renders no link while a link part does', async () => {
    const r = await shown(by(1, { body: 'mira https://example.org y https://example.org' }));
    await answered(r, { parts: [{ kind: 'text', text: 'look at https://evil.example/x and ' }, { kind: 'link', text: 'https://example.org' }] });
    const body = document.querySelector('.translated-body');
    const links = body?.querySelectorAll('a') ?? [];
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute('href')).toBe('https://example.org/');
    expect(body?.textContent).toContain('https://evil.example/x');
  });

  it('a text part is never Markdown, a mention or HTML', async () => {
    const r = await shown(by(1));
    await answered(r, { parts: [{ kind: 'text', text: '**bold** <b>x</b> @everyone' }] });
    const body = document.querySelector('.translated-body');
    expect(body?.querySelector('strong, b')).toBeNull();
    expect(body?.textContent).toContain('**bold** <b>x</b> @everyone');
  });

  it('a spoiler part stays hidden behind the spoiler control', async () => {
    const r = await shown(by(1, { body: 'el final: ||muere el héroe||' }));
    await answered(r, { parts: [{ kind: 'text', text: 'the ending: ' }, { kind: 'spoiler', parts: [{ kind: 'text', text: 'the hero dies' }] }] });
    expect(screen.queryByText('the hero dies')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Reveal spoiler' }));
    expect(screen.getByText('the hero dies')).toBeTruthy();
  });

  it('code and code block parts are drawn as the original draws them', async () => {
    const r = await shown(by(1, { body: 'usa `npm ci`' }));
    await answered(r, { parts: [{ kind: 'text', text: 'use ' }, { kind: 'code', text: 'npm ci' }, { kind: 'code_block', text: 'make check' }] });
    const body = document.querySelector('.translated-body');
    expect(body?.querySelector('code')?.textContent).toBe('npm ci');
    expect(body?.querySelector('pre code')?.textContent).toBe('make check');
  });
});

describe('the scroll anchor (design §6.2, UX-07)', () => {
  it('keeps the message the reader was reading where it was when a translation above it arrives', async () => {
    const r = rig();
    await r.client.start();
    r.hub.hello();
    await settle();
    const messages = [by(1), by(2, { body: 'Segundo mensaje' })];
    const chat: ChannelChat = { byId: new Map(messages.map((m) => [m.id, m])), pending: [], sentIds: new Set(), history: 'ready', older: 'idle', exhausted: true, trimmed: false, dropped: 0, nextLocalId: 1, edits: new Map(), final: new Set() };
    // Row 1 is above the view; row 2 is read at 20 px below the log's top,
    // and moves down by 30 px once row 1 shows its (taller) translation.
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function rect(this: HTMLElement) {
      const id = this.dataset.messageId;
      const grown = document.querySelector('li[data-message-id="1"] .translated-body') !== null ? 30 : 0;
      const box = (top: number, height: number) => ({ top, bottom: top + height, left: 0, right: 300, width: 300, height, x: 0, y: top, toJSON: () => ({}) }) as DOMRect;
      if (id === '1') return box(-100 + 0, 80 + grown);
      if (id === '2') return box(20 + grown, 40);
      return box(0, 200);
    });
    render(
      <TranslationProvider client={r.client}>
        <Conversation channelId={7} channel="general" chat={chat} live="open" people={people} nets={new Map()} viewer={3} draft="" target={{ net: null, whisper: null, refusal: null, note: null }} monitored={new Set()} onDraft={() => undefined} onTarget={() => undefined} onSend={() => undefined} onReplySend={() => undefined} onRetrySend={() => undefined} onDismissSend={() => undefined} onLoadOlder={() => undefined} onReload={() => undefined} onBottom={() => undefined} />
      </TranslationProvider>,
    );
    const log = screen.getByRole('log', { name: 'Messages' });
    Object.defineProperty(log, 'scrollHeight', { configurable: true, value: 1000 });
    Object.defineProperty(log, 'clientHeight', { configurable: true, value: 200 });
    log.scrollTop = 300;
    fireEvent.scroll(log);
    await answered(r, {});
    expect(screen.getByText('Hello friends')).toBeTruthy();
    expect(log.scrollTop).toBe(330);
  });
});

describe('Settings → Language and translation (design §6.1)', () => {
  async function section(setup?: Parameters<typeof rig>[0], guest = false): Promise<Rig> {
    const r = rig(setup, guest);
    await r.client.start();
    await settle();
    render(<TranslationProvider client={r.client}><TranslationSettings guest={guest} /></TranslationProvider>);
    return r;
  }

  it('is hidden entirely while the server has no provider', async () => {
    await section((api) => { api.settingsAnswer = { ok: false, failure: 'unavailable' }; });
    expect(screen.queryByText('Language and translation')).toBeNull();
  });

  it('is hidden while the server switch is off', async () => {
    await section((api) => { api.settingsAnswer = { ok: true, value: settingsFor('p1', 1, { enabled: false }) }; });
    expect(screen.queryByText('Language and translation')).toBeNull();
  });

  it('shows where text goes and saves the preference whole', async () => {
    const r = await section((api) => { api.prefsAnswer = { ...api.prefsAnswer, never_translate: ['en'] }; });
    const region = screen.getByRole('region', { name: 'Language and translation' });
    expect(region.textContent).toContain('translate.lan:5000');
    expect(region.textContent).toContain("run by this server's operator");
    fireEvent.change(within(region).getByLabelText('Preferred reading language'), { target: { value: 'fr' } });
    fireEvent.click(within(region).getByLabelText('Translate messages automatically'));
    fireEvent.click(within(region).getByRole('button', { name: 'Save' }));
    await act(async () => { await settle(); });
    expect(r.api.puts.at(-1)).toEqual({ target: 'fr', auto: true, never_translate: ['en'], disclosure_ack_provider_id: 'p1' });
    expect(within(region).getByText('Saved.')).toBeTruthy();
  });

  it('keeps every edit made during a save for the next save', async () => {
    const r = await section((api) => { api.prefsAnswer = { ...api.prefsAnswer, never_translate: ['en'] }; });
    const answer = later<Awaited<ReturnType<typeof r.api.putPreferences>>>();
    vi.spyOn(r.api, 'putPreferences').mockReturnValueOnce(answer.promise);
    const region = within(screen.getByRole('region', { name: 'Language and translation' }));
    const target = region.getByLabelText('Preferred reading language');
    const auto = region.getByLabelText('Translate messages automatically');
    const languages = within(region.getByRole('group', { name: "Don't translate" }));
    const spanish = languages.getByLabelText('Spanish');
    fireEvent.change(target, { target: { value: 'fr' } });
    fireEvent.click(region.getByRole('button', { name: 'Save' }));
    expect(r.api.putPreferences).toHaveBeenCalledWith({
      target: 'fr', auto: false, never_translate: ['en'], disclosure_ack_provider_id: 'p1',
    });

    fireEvent.change(target, { target: { value: 'es' } });
    fireEvent.click(auto);
    fireEvent.click(spanish);
    await act(async () => {
      answer.resolve({ ok: true, value: { target: 'fr', auto: false, never_translate: ['en'], disclosure_ack_provider_id: 'p1' } });
      await answer.promise;
    });
    expect(region.getByRole('status').textContent).toBe('Not saved yet.');
    expect(target).toHaveProperty('value', 'es');
    expect(auto).toHaveProperty('checked', true);
    expect(spanish).toHaveProperty('checked', true);

    fireEvent.click(region.getByRole('button', { name: 'Save' }));
    await act(settle);
    expect(r.api.puts.at(-1)).toMatchObject({ target: 'es', auto: true, never_translate: ['en', 'es'] });
    expect(region.getByRole('status').textContent).toBe('Saved.');
    fireEvent.click(spanish);
    expect(region.getByRole('status').textContent).not.toBe('Saved.');

    const english = languages.getByLabelText('English');
    fireEvent.click(english);
    vi.mocked(r.api.putPreferences).mockResolvedValueOnce({ ok: true, value: { target: 'es', auto: true, disclosure_ack_provider_id: 'p1' } });
    fireEvent.click(region.getByRole('button', { name: 'Save' }));
    await act(settle);
    expect(r.api.putPreferences).toHaveBeenLastCalledWith({
      target: 'es', auto: true, never_translate: [], disclosure_ack_provider_id: 'p1',
    });
    expect(english).toHaveProperty('checked', false);
    expect(region.getByRole('status').textContent).toBe('Saved.');
  });

  it.each([
    { button: 'Save', turnOn: false },
    { button: 'Accept and translate', turnOn: true },
  ])('keeps $button focusable while it saves, and sends one request for two presses (#3777)', async ({ button, turnOn }) => {
    const r = await section((api) => { api.prefsAnswer = { auto: false }; });
    r.api.putPreferences = (prefs) => {
      r.api.puts.push(prefs);
      return held();
    };
    const region = screen.getByRole('region', { name: 'Language and translation' });
    if (turnOn) {
      fireEvent.click(within(region).getByLabelText('Translate messages automatically'));
      fireEvent.click(within(region).getByRole('button', { name: 'Save' }));
    }
    pressTwice(screen.getByRole('button', { name: button }));
    await act(async () => { await settle(); });
    expect(r.api.puts).toHaveLength(1);
  });

  it('turning automatic translation on shows the disclosure first when it was not accepted', async () => {
    const r = await section((api) => { api.prefsAnswer = { auto: false }; });
    const region = screen.getByRole('region', { name: 'Language and translation' });
    expect(within(region).getByText("You haven't accepted this translation service yet.")).toBeTruthy();
    fireEvent.click(within(region).getByLabelText('Translate messages automatically'));
    fireEvent.click(within(region).getByRole('button', { name: 'Save' }));
    const sheet = screen.getByRole('dialog', { name: 'Before you translate' });
    expect(sheet.textContent).toContain('translate.lan:5000');
    expect(sheet.textContent).toContain('Nothing is kept after a request.');
    expect(r.api.puts).toEqual([]);
    fireEvent.click(within(sheet).getByRole('button', { name: 'Accept and translate' }));
    await act(async () => { await settle(); });
    expect(r.api.puts.map((p) => p.disclosure_ack_provider_id)).toEqual(['p1', 'p1']);
    expect(r.api.puts.at(-1)?.auto).toBe(true);
  });

  it('a guest is told preferences are for members', async () => {
    await section((api) => { api.prefsAnswer = { auto: false }; }, true);
    expect(screen.getByText('As a guest you can translate a message from its menu. Preferences are for members.')).toBeTruthy();
    expect(screen.queryByLabelText('Preferred reading language')).toBeNull();
  });
});

describe('the bounded chat menu (design §6.3)', () => {
  function stubNarrow(narrow: boolean) {
    vi.stubGlobal('matchMedia', (query: string): MediaQueryList => ({
      matches: narrow && query.includes('max-width: 699px'),
      media: query,
      onchange: null,
      addListener: () => undefined,
      removeListener: () => undefined,
      addEventListener: () => undefined,
      removeEventListener: () => undefined,
      dispatchEvent: () => false,
    }));
  }
  afterEach(() => { vi.unstubAllGlobals(); });

  it('below 700 px is a sheet whose bottom is the composer top, bounded by the room above it', () => {
    stubNarrow(true);
    vi.spyOn(window, 'innerHeight', 'get').mockReturnValue(640);
    const { container } = render(
      <div className="conversation-feed">
        <ol><li><span className="message-menu"><div className="actions-menu chat" role="menu" /></span></li></ol>
        <form className="composer" />
      </div>,
    );
    const composer = container.querySelector<HTMLElement>('form.composer');
    if (composer === null) throw new Error('no composer');
    vi.spyOn(composer, 'getBoundingClientRect').mockReturnValue({ top: 520, bottom: 640, left: 0, right: 360, width: 360, height: 120, x: 0, y: 520, toJSON: () => ({}) });
    const popup = container.querySelector<HTMLElement>('[role="menu"]');
    if (popup === null) throw new Error('no menu');
    placeChatMenu(popup, null);
    expect(popup.classList.contains('chat-sheet')).toBe(true);
    expect(popup.style.getPropertyValue('--chat-menu-bottom')).toBe('120px');
    expect(popup.style.getPropertyValue('--chat-menu-room')).toBe('512px');
  });

  it('ignores the composer of a thread drawn under another message', () => {
    stubNarrow(true);
    vi.spyOn(window, 'innerHeight', 'get').mockReturnValue(640);
    const { container } = render(
      <div className="conversation-feed">
        <ol>
          <li><span className="message-menu"><div className="actions-menu chat" role="menu" /></span><div className="thread-slot"><form className="composer thread" /></div></li>
        </ol>
        <form className="composer main" />
      </div>,
    );
    const main = container.querySelector<HTMLElement>('form.composer.main');
    const thread = container.querySelector<HTMLElement>('form.composer.thread');
    if (main === null || thread === null) throw new Error('no composers');
    vi.spyOn(main, 'getBoundingClientRect').mockReturnValue({ top: 560, bottom: 640, left: 0, right: 320, width: 320, height: 80, x: 0, y: 560, toJSON: () => ({}) });
    vi.spyOn(thread, 'getBoundingClientRect').mockReturnValue({ top: 100, bottom: 160, left: 0, right: 320, width: 320, height: 60, x: 0, y: 100, toJSON: () => ({}) });
    const popup = container.querySelector<HTMLElement>('[role="menu"]');
    if (popup === null) throw new Error('no menu');
    placeChatMenu(popup, null);
    expect(popup.style.getPropertyValue('--chat-menu-bottom')).toBe('80px');
  });

  it('wider, opens toward the larger side when the room below is short, bounded by it', () => {
    stubNarrow(false);
    vi.spyOn(window, 'innerHeight', 'get').mockReturnValue(800);
    const { container } = render(
      <div role="log" aria-label="Messages">
        <span className="message-menu"><div className="actions-menu chat" role="menu" /></span>
      </div>,
    );
    const log = container.querySelector<HTMLElement>('[role="log"]');
    const popup = container.querySelector<HTMLElement>('[role="menu"]');
    const anchor = popup?.parentElement;
    if (log === null || popup === null || anchor === null || anchor === undefined) throw new Error('no menu');
    vi.spyOn(log, 'getBoundingClientRect').mockReturnValue({ top: 100, bottom: 700, left: 0, right: 900, width: 900, height: 600, x: 0, y: 100, toJSON: () => ({}) });
    vi.spyOn(anchor, 'getBoundingClientRect').mockReturnValue({ top: 600, bottom: 640, left: 800, right: 840, width: 40, height: 40, x: 800, y: 600, toJSON: () => ({}) });
    Object.defineProperty(popup, 'scrollHeight', { configurable: true, value: 300 });
    placeChatMenu(popup, null);
    expect(popup.classList.contains('opens-up')).toBe(true);
    expect(popup.style.getPropertyValue('--chat-menu-room')).toBe('492px');
  });

  it('Arrow keys, Home and End scroll the focused item into view', async () => {
    const reveal = vi.fn();
    Object.defineProperty(HTMLElement.prototype, 'scrollIntoView', { configurable: true, writable: true, value: reveal });
    try {
      await shown(by(1));
      const menu = openMenu();
      fireEvent.keyDown(menu, { key: 'End' });
      expect(document.activeElement?.textContent).toBe('Copy text');
      expect(reveal).toHaveBeenLastCalledWith({ block: 'nearest' });
      fireEvent.keyDown(menu, { key: 'Home' });
      expect(document.activeElement?.textContent).toBe('Translate');
      // Once on opening, then once for each key.
      expect(reveal).toHaveBeenCalledTimes(3);
    } finally {
      delete (HTMLElement.prototype as { scrollIntoView?: unknown }).scrollIntoView;
    }
  });

  it('is the chat placement in a conversation only: the class marks it', async () => {
    await shown(by(1));
    expect(openMenu().classList.contains('chat')).toBe(true);
  });
});

describe("whoami's translation capability", () => {
  it('without it nothing is asked and nothing drawn; when it turns on, the settings are read once', async () => {
    const api = new FakeApi();
    const hub = new FakeHub();
    const clock = new ManualClock();
    const page = (available: boolean) => (
      <TranslationProvider api={api} hub={hub} clock={clock} available={available}>
        <TranslationSettings guest={false} />
      </TranslationProvider>
    );
    const { rerender } = render(page(false));
    await act(async () => { await settle(); });
    expect(api.settingsReads).toBe(0);
    expect(hub.subscribers.size).toBe(0);
    expect(screen.queryByRole('region', { name: 'Language and translation' })).toBeNull();
    rerender(page(true));
    await act(async () => { await settle(); });
    expect(api.settingsReads).toBe(1);
    expect(await screen.findByRole('region', { name: 'Language and translation' })).toBeTruthy();
  });
});

describe('the review of #2837', () => {
  const where = () => {
    const at = document.activeElement;
    return at === document.body || at === null ? 'BODY' : (at.getAttribute('aria-label') ?? at.textContent);
  };

  it('a message menu in search results keeps the plain placement, not the chat sheet', async () => {
    const r = rig();
    await r.client.start();
    r.hub.hello();
    await settle();
    render(<TranslationProvider client={r.client}><ol><Message message={by(1)} people={people} nets={new Map()} viewer={3} channel="general" sent={false} cont={false} inSearch /></ol></TranslationProvider>);
    expect(openMenu().classList.contains('chat')).toBe(false);
  });

  it('a chat menu never measures against a hidden composer (search open): it is bounded by the screen, not 0', () => {
    vi.stubGlobal('matchMedia', (query: string): MediaQueryList => ({
      matches: query.includes('max-width: 699px'), media: query, onchange: null,
      addListener: () => undefined, removeListener: () => undefined, addEventListener: () => undefined, removeEventListener: () => undefined, dispatchEvent: () => false,
    }));
    vi.spyOn(window, 'innerHeight', 'get').mockReturnValue(844);
    try {
      const { container } = render(
        <section className="conversation">
          <section className="search-panel"><ol><li><span className="message-menu"><div className="actions-menu chat" role="menu" /></span></li></ol></section>
          <div className="conversation-body" hidden><div className="conversation-feed" /><form className="composer" /></div>
        </section>,
      );
      const popup = container.querySelector<HTMLElement>('[role="menu"]');
      if (popup === null) throw new Error('no menu');
      // jsdom answers every box with zeros, as a browser does for display: none.
      placeChatMenu(popup, null);
      expect(popup.style.getPropertyValue('--chat-menu-bottom')).toBe('0px');
      expect(popup.style.getPropertyValue('--chat-menu-room')).toBe('836px');
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('focus goes back to More actions after Translate, Show original and Escape in the language sheet', async () => {
    const r = await shown(by(1));
    const more = screen.getByRole('button', { name: /^More actions for ada's message/ });
    fireEvent.click(within(openMenu()).getByRole('menuitem', { name: 'Translate' }));
    await act(async () => { await settle(); });
    expect(document.activeElement).toBe(more);
    act(() => { r.hub.ready(item(r.api.last(), 1)); });
    fireEvent.click(within(openMenu()).getByRole('menuitem', { name: 'Show original' }));
    expect(document.activeElement).toBe(more);
    fireEvent.click(within(openMenu()).getByRole('menuitem', { name: 'Translate to…' }));
    await act(async () => { await settle(); });
    const sheet = screen.getByRole('dialog', { name: 'Translate to…' });
    expect(where()).not.toBe('BODY');
    expect(document.activeElement?.getAttribute('type')).toBe('search');
    fireEvent.keyDown(sheet, { key: 'Escape' });
    await act(async () => { await settle(); });
    expect(document.activeElement).toBe(more);
  });

  it('the disclosure returns focus to More actions when it closes, and to the row if the opener went', async () => {
    const r = await shown(by(1), (api) => { api.prefsAnswer = { auto: false }; });
    const more = screen.getByRole('button', { name: /^More actions for ada's message/ });
    fireEvent.click(within(openMenu()).getByRole('menuitem', { name: 'Translate' }));
    await act(async () => { await settle(); });
    const dialog = screen.getByRole('dialog', { name: 'Before you translate' });
    expect(document.activeElement?.textContent).toBe('Before you translate');
    fireEvent.keyDown(dialog, { key: 'Escape' });
    await act(async () => { await settle(); });
    expect(document.activeElement).toBe(more);
    // The opener goes (a row drawn again): focus finds the message's button.
    const opener = document.createElement('button');
    document.body.append(opener);
    opener.focus();
    act(() => { r.client.translate(general, 1, revision); });
    opener.remove();
    act(() => { r.client.closeSheet(); });
    expect(document.activeElement).toBe(more);
  });

  it('the disclosure keeps focus inside (Shift+Tab from its heading) and the page behind it inert', async () => {
    await shown(by(1), (api) => { api.prefsAnswer = { auto: false }; });
    fireEvent.click(within(openMenu()).getByRole('menuitem', { name: 'Translate' }));
    await act(async () => { await settle(); });
    const dialog = screen.getByRole('dialog', { name: 'Before you translate' });
    fireEvent.keyDown(dialog, { key: 'Tab', shiftKey: true });
    expect(document.activeElement?.textContent).toBe('Cancel');
    fireEvent.keyDown(dialog, { key: 'Tab' });
    expect(document.activeElement?.textContent).toBe('Accept and translate');
    const list = document.querySelector('ol');
    expect((list as HTMLElement & { inert?: boolean }).inert).toBe(true);
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    await act(async () => { await settle(); });
    expect((list as HTMLElement & { inert?: boolean }).inert).toBe(false);
  });

  it.each([
    ['a file', { schema: 'conch.file_attachment.v1', data: { file_ids: [9] } }],
    ['an approval', { schema: 'conch.approval.v1', data: {} }],
  ])('offers no translation on %s', async (_name, payload) => {
    await shown(by(1, { payload }));
    expect(menuItems()).not.toContain('Translate');
    expect(menuItems()).not.toContain('Translate to…');
  });

  it('a request refused whole says so on the row with Retry; own sign-in needed says why, with none', async () => {
    const r = await shown(by(1), (api) => { api.answer = () => ({ ok: false, failure: 'refused', code: 'invalid_request' }); });
    fireEvent.click(within(openMenu()).getByRole('menuitem', { name: 'Translate' }));
    await act(async () => { await settle(); });
    expect(document.querySelector('.translation-line')?.textContent).toContain("Couldn't translate");
    expect(screen.getByRole('button', { name: /^Retry translating/ })).toBeTruthy();
    expect(screen.queryByText('Translating…')).toBeNull();
    r.api.answer = () => ({ ok: false, failure: 'refused', code: 'own_sign_in_required' });
    fireEvent.click(screen.getByRole('button', { name: /^Retry translating/ }));
    await act(async () => { await settle(); });
    expect(document.querySelector('.translation-line')?.textContent).toBe('Translating needs your own sign-in. Sign in as yourself to translate.');
    expect(screen.queryByRole('button', { name: /^Retry translating/ })).toBeNull();
  });

  it('a network failure shows failed, not "Translating…"', async () => {
    await shown(by(1), (api) => { api.answer = () => ({ ok: false, failure: 'network' }); });
    fireEvent.click(within(openMenu()).getByRole('menuitem', { name: 'Translate' }));
    await act(async () => { await settle(); });
    expect(screen.queryByText('Translating…')).toBeNull();
    expect(document.querySelector('.translation-line')?.textContent).toContain("Couldn't translate");
  });

  it('under StrictMode the provider still reads, subscribes and draws', async () => {
    const api = new FakeApi();
    const hub = new FakeHub();
    const clock = new ManualClock();
    render(<StrictMode><TranslationProvider api={api} hub={hub} clock={clock}><TranslationSettings guest={false} /></TranslationProvider></StrictMode>);
    await act(async () => { await settle(); await settle(); });
    expect(hub.subscribers.size).toBe(1);
    expect(screen.getByRole('region', { name: 'Language and translation' })).toBeTruthy();
  });

  it('the settings form keeps unsaved edits across a background read', async () => {
    const r = rig((api) => { api.prefsAnswer = { auto: false, target: 'en', disclosure_ack_provider_id: 'p1' }; });
    await r.client.start();
    r.hub.hello();
    await settle();
    render(<TranslationProvider client={r.client}><TranslationSettings guest={false} /></TranslationProvider>);
    const auto = screen.getByRole<HTMLInputElement>('checkbox', { name: 'Translate messages automatically' });
    fireEvent.click(auto);
    expect(auto.checked).toBe(true);
    // A reconnect reads the same preference again.
    await act(async () => { r.hub.drop(); r.hub.hello(); await settle(); });
    expect(screen.getByRole<HTMLInputElement>('checkbox', { name: 'Translate messages automatically' }).checked).toBe(true);
  });

  it("a row is drawn again only for its own message's changes", async () => {
    const r = rig();
    await r.client.start();
    r.hub.hello();
    await settle();
    const draws = { one: 0, two: 0 };
    function Probe({ id }: { readonly id: 1 | 2 }) {
      useTranslationRow(placeKey(general), keyOf(general, id));
      const n = useRef(0);
      n.current += 1;
      draws[id === 1 ? 'one' : 'two'] = n.current;
      return null;
    }
    render(<TranslationProvider client={r.client}><Probe id={1} /><Probe id={2} /></TranslationProvider>);
    const before = { ...draws };
    act(() => { r.client.translate(general, 1, revision); });
    await act(async () => { await settle(); });
    expect(draws.one).toBeGreaterThan(before.one);
    expect(draws.two).toBe(before.two);
  });
});

describe('the second review of #2837: focus when the opener has gone', () => {
  it('Settings, Review and accept, then Accept: the button goes; focus to the section\'s first control', async () => {
    const r = rig((api) => { api.prefsAnswer = { auto: false, target: 'en' }; });
    await r.client.start();
    r.hub.hello();
    await settle();
    render(<TranslationProvider client={r.client}><main><TranslationSettings guest={false} /></main></TranslationProvider>);
    const open = screen.getByRole('button', { name: 'Review and accept' });
    open.focus();
    fireEvent.click(open);
    await act(async () => { await settle(); });
    fireEvent.click(within(screen.getByRole('dialog', { name: 'Before you translate' })).getByRole('button', { name: 'Accept' }));
    await act(async () => { await settle(); await settle(); });
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(screen.queryByRole('button', { name: 'Review and accept' })).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole('combobox', { name: 'Preferred reading language' }));
  });

  it('Settings, Save with automatic on, then Accept and translate: Save is busy; focus to the first enabled control', async () => {
    const r = rig((api) => { api.prefsAnswer = { auto: false, target: 'en' }; });
    await r.client.start();
    r.hub.hello();
    await settle();
    render(<TranslationProvider client={r.client}><main><TranslationSettings guest={false} /></main></TranslationProvider>);
    fireEvent.click(screen.getByRole('checkbox', { name: 'Translate messages automatically' }));
    const save = screen.getByRole('button', { name: 'Save' });
    save.focus();
    fireEvent.click(save);
    await act(async () => { await settle(); });
    fireEvent.click(within(screen.getByRole('dialog', { name: 'Before you translate' })).getByRole('button', { name: 'Accept and translate' }));
    await act(async () => { await settle(); await settle(); });
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(document.activeElement).not.toBe(document.body);
    expect(document.activeElement?.closest('.translation-settings')).not.toBeNull();
  });

  it("the conversation's banner, Review, then Accept: the banner goes; focus to the composer", async () => {
    const r = rig((api) => { api.prefsAnswer = { auto: true, target: 'en', disclosure_ack_provider_id: 'old' }; });
    await r.client.start();
    r.hub.hello();
    await settle();
    render(
      <TranslationProvider client={r.client}>
        <section className="conversation">
          <TranslationNotes place={placeKey(general)} />
          <ol><li>a message</li></ol>
          <form className="composer"><textarea aria-label="Message #general" /></form>
        </section>
      </TranslationProvider>,
    );
    const review = screen.getByRole('button', { name: 'Review' });
    review.focus();
    fireEvent.click(review);
    await act(async () => { await settle(); });
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Accept' }));
    await act(async () => { await settle(); await settle(); });
    expect(screen.queryByRole('button', { name: 'Review' })).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole('textbox', { name: 'Message #general' }));
  });

  it("an explicit outcome is said in a visually hidden line, so the row's height never changes", async () => {
    const r = await shown(by(1));
    await answered(r, {});
    const status = document.querySelector('li[data-message-id="1"] [role="status"]');
    expect(status?.textContent).toBe('Translation ready');
    expect(status?.classList.contains('vh')).toBe(true);
  });
});
