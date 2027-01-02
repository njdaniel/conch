import { act, cleanup, fireEvent, render, renderHook, screen, waitFor, within } from '@testing-library/react';
import { useContext, useLayoutEffect } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { dmTransport, type ApiResult, type DmCall } from '../api';
import { heldOverText, heldText, pausedText } from '../Composer';
import { uploadRefusalLine } from '../fileSize';
import { clearStored, loadDmStored } from '../state/draftStore';
import { createDmSession, failureOf, type DmApi, type DmFailure, type DmResult } from './api';
import { DmComposer } from './DmComposer';
import { DmContext, DmProvider, useDm, useDmValue } from './DmContext';
import { DmInbox } from './DmInbox';
import { DmRoute } from './DmRoute';
import { DmTranscript } from './DmTranscript';
import { dmDraft } from './drafts';
import { canRetrySend, pendingSends, removedBody, settle } from './model';
import type { InboxStatus } from './useDmInbox';
import { goneFiles } from './refusedFiles';
import { useDmTranscript } from './useDmTranscript';
import { conversation, fake, file, fixture, later, me, mockOperationAvailability, ownMessage, peerMessage, snapshot } from './testkit';

const scope = 'https://a.example|3';
const ready = () => screen.findByRole<HTMLTextAreaElement>('textbox', { name: 'Message to Grace' });
const editor = () => screen.queryByRole<HTMLTextAreaElement>('textbox', { name: 'Edit message' });
const draftText = 'I wrote this.\nKeep the last line and spaces.  ';
function openEditor(row: Pick<typeof screen, 'getByRole'> = screen) {
  fireEvent.click(row.getByRole('button', { name: /^More actions for your message/ }));
  fireEvent.click(screen.getByRole('menuitem', { name: 'Edit' }));
}
function editMessage(row: Pick<typeof screen, 'getByRole'> = screen) {
  openEditor(row);
  fireEvent.change(screen.getByRole('textbox', { name: 'Edit message' }), { target: { value: draftText } });
}
function messageRow(body: string) {
  const row = screen.getByText(body).closest('li');
  if (row === null) throw new Error('Missing message row');
  return within(row);
}
const pick = (...names: string[]) => fireEvent.change(screen.getByLabelText('Attach a file'), {
  target: { files: names.map((name) => new File(['x'], name)) },
});
const uploaded = (filename: string, id = 41) => ({ ok: true as const, value: { ...file(), id, filename } });
// The server still has the file, so it cannot be told why it was refused.
const still = (filename: string, kept = 41) => vi.fn<DmApi['fileMeta']>((_conversation, id) =>
  Promise.resolve(id === kept ? uploaded(filename, id) : { ok: true, value: file() }));

function routes(api: DmApi, id: number) {
  return <DmProvider api={api} scope={scope} me={me}><DmRoute conversationId={id} /></DmProvider>;
}

function Access({ api, allowed }: { readonly api: DmApi; readonly allowed: boolean }) {
  const { dmAccess } = useDmValue(allowed, scope, me, api);
  return <DmContext.Provider value={dmAccess}><DmRoute conversationId={12} /></DmContext.Provider>;
}

beforeEach(() => { mockOperationAvailability({ uploadDmFile: true }); });
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  clearStored();
});

describe('DM composer connection and access', () => {
  it('keeps writing and asks for a fresh Send after a break', async () => {
    const changes = vi.fn<DmApi['changes']>().mockResolvedValue({ ok: false, failure: 'network' });
    const f = fake({ changes });
    render(routes(f.api, 12));
    const box = await ready();
    const send = screen.getByRole<HTMLButtonElement>('button', { name: 'Send' });
    box.focus();
    fireEvent.change(box, { target: { value: 'Before ' } });
    expect(send.disabled).toBe(false);
    await act(() => {
      f.connection(false);
      f.frames({ type: 'lost' });
      return Promise.resolve();
    });
    expect(document.activeElement).toBe(box);
    fireEvent.change(box, { target: { value: 'Before and during' } });
    expect(box.value).toBe('Before and during');
    expect(send.disabled).toBe(true);
    expect(box.getAttribute('aria-describedby')).toBe(screen.getByText(pausedText).id);
    fireEvent.keyDown(box, { key: 'Enter' });
    expect(screen.getByRole('alert').textContent).toBe(`${heldText} ${pausedText}`);
    expect(f.api.send).not.toHaveBeenCalled();
    changes.mockResolvedValue({ ok: true, value: { messages: [] } });
    await act(() => { f.connection(true); return Promise.resolve(); });
    expect(screen.getByRole('alert').textContent).toBe(heldOverText);
    expect(document.activeElement).toBe(box);
    expect(box.value).toBe('Before and during');
    fireEvent.keyDown(box, { key: 'Enter', repeat: true });
    expect(f.api.send).not.toHaveBeenCalled();
    await act(() => { fireEvent.click(send); return Promise.resolve(); });
    expect(f.api.send).toHaveBeenCalledExactlyOnceWith(12, expect.objectContaining({ body: 'Before and during' }));
  });

  it('says when a file is dropped before the conversation loads', async () => {
    const history = later<Awaited<ReturnType<DmApi['history']>>>();
    const f = fake({
      history: vi.fn(() => history.promise),
      uploadFile: vi.fn<DmApi['uploadFile']>().mockResolvedValue(uploaded('early.txt')),
    });
    render(routes(f.api, 12));
    const loading = screen.getByText('Loading conversation…');
    const dataTransfer = { files: [new File(['x'], 'early.txt')], types: ['Files'] };
    expect(fireEvent.dragOver(loading, { dataTransfer })).toBe(false);
    expect(fireEvent.drop(loading, { dataTransfer })).toBe(false);
    expect(screen.getByRole('alert').textContent).toBe('Wait for the server to connect, then add the file again.');
    await act(async () => {
      history.resolve({ ok: true, value: { order: 'desc', messages: [] } });
      await history.promise;
    });
    const box = await ready();
    expect(screen.getByRole('alert').textContent).toBe('Wait for the server to connect, then add the file again.');
    expect(f.api.uploadFile).not.toHaveBeenCalled();
    fireEvent.drop(box, { dataTransfer });
    await screen.findByRole('button', { name: 'Remove early.txt' });
    expect(screen.queryByRole('alert')).toBeNull();
    expect(f.api.uploadFile).toHaveBeenCalledOnce();
  });

  it('keeps the draft private through a temporary 403 and restores it within the sign-in', async () => {
    let deny = false;
    const reread = vi.spyOn(dmTransport, 'read').mockImplementation(<T,>(request: DmCall): Promise<ApiResult<T>> => {
      if (request.op === 'dmSnapshot') return Promise.resolve(deny
        ? { ok: false, failure: 'invalid', status: 403 }
        : { ok: true, value: snapshot() as T });
      if (request.op === 'getDm') return Promise.resolve({ ok: true, value: conversation() as T });
      if (request.op === 'listDmMessages') return Promise.resolve({ ok: true, value: { messages: [peerMessage()] } as T });
      if (request.op === 'listDmChanges') return Promise.resolve({ ok: true, value: { messages: [] } as T });
      if (request.op === 'getDmPreferences') return Promise.resolve({ ok: true, value: fixture<T>('dm-preferences-v1') });
      throw new Error(`Unexpected DM read ${request.op}`);
    });
    function Page() {
      const { dmAccess } = useDmValue(true, scope, me);
      return <DmContext.Provider value={dmAccess}><DmInbox /><DmRoute conversationId={12} /></DmContext.Provider>;
    }
    render(<Page />);
    fireEvent.change(await ready(), { target: { value: draftText } });
    expect(screen.getByText(peerMessage().body)).toBeDefined();
    const stored = loadDmStored(me, scope);
    const before = reread.mock.calls.length;
    deny = true;
    const refocus = () => act(() => {
      window.dispatchEvent(new Event('focus'));
      return Promise.resolve();
    });
    await refocus();
    expect(reread.mock.calls.length).toBeGreaterThan(before);
    expect(screen.queryByText(peerMessage().body)).toBeNull();
    expect(screen.queryByRole('heading', { name: 'Grace' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Send' })).toBeNull();
    expect(screen.getByText(/The server denied access to direct messages/)).toBeDefined();
    expect(loadDmStored(me, scope)).toEqual(stored);
    deny = false;
    await refocus();
    expect((await ready()).value).toBe(draftText);
  });
});

describe('DM draft edits', () => {
  it.each(['unchanged', 'edited', 'removed'] as const)('restores an edit after switching when the message is %s', async (state) => {
    const original = ownMessage();
    let held = original;
    const history = vi.fn<DmApi['history']>().mockImplementation(() =>
      Promise.resolve({ ok: true, value: { order: 'desc', messages: [peerMessage(), held] } }),
    );
    const { api } = fake({ history });
    const storage = vi.spyOn(Storage.prototype, 'setItem');
    const page = (id: number) => <><button type="button">Outside the conversation</button>{routes(api, id)}</>;
    const { rerender } = render(page(12));
    await ready();
    editMessage();
    expect(document.activeElement).toBe(editor());
    rerender(page(14));
    await ready();
    expect(editor()).toBeNull();
    const outside = screen.getByRole('button', { name: 'Outside the conversation' });
    outside.focus();

    if (state === 'edited') held = { ...original, revision: 8, body: 'Changed on another device' };
    if (state === 'removed') held = { ...original, revision: 8, body: removedBody, removed: true, file_ids: undefined };
    rerender(page(12));
    await ready();
    expect(document.activeElement).toBe(outside);
    expect(storage).not.toHaveBeenCalled();
    if (state === 'removed') {
      expect(editor()).toBeNull();
      const kept = screen.getByRole<HTMLTextAreaElement>('textbox', { name: 'Your unsaved edit' });
      expect(kept.readOnly).toBe(true);
      expect(kept.value).toBe(draftText);
      expect(screen.getByRole('alert').textContent).toContain(removedBody);
      expect(screen.queryByRole('button', { name: 'Save' })).toBeNull();
      fireEvent.click(screen.getByRole('button', { name: 'Discard edit' }));
      expect(screen.queryByRole('textbox', { name: 'Your unsaved edit' })).toBeNull();
    } else {
      expect(editor()?.value).toBe(draftText);
      fireEvent.click(screen.getByRole('button', { name: 'Save' }));
      if (state === 'edited') {
        expect(screen.getByRole('region', { name: 'Newer message text' }).textContent).toBe(held.body);
        expect(editor()?.value).toBe(draftText);
      } else {
        expect(api.edit).toHaveBeenCalledExactlyOnceWith(12, original.id, draftText);
        await waitFor(() => { expect(editor()).toBeNull(); });
      }
    }
    if (state !== 'unchanged') expect(api.edit).not.toHaveBeenCalled();
  });

  it('offers a copy of the draft until an earlier page brings back its message', async () => {
    const original = ownMessage();
    const newest = peerMessage();
    const history = vi.fn<DmApi['history']>()
      .mockResolvedValue({ ok: true, value: { order: 'desc', messages: [newest], next_before: newest.id } })
      .mockResolvedValueOnce({ ok: true, value: { order: 'desc', messages: [newest, original] } });
    const { api } = fake({ history });
    const { rerender } = render(routes(api, 12));
    await ready();
    editMessage();
    rerender(routes(api, 14));
    await ready();
    rerender(routes(api, 12));
    await ready();
    expect(editor()).toBeNull();
    expect(screen.getByRole('alert').textContent).toContain('not in the loaded history');
    expect(screen.getByRole<HTMLTextAreaElement>('textbox', { name: 'Your unsaved edit' }).value).toBe(draftText);
    history.mockResolvedValueOnce({ ok: true, value: { order: 'desc', messages: [original] } });
    fireEvent.click(screen.getByRole('button', { name: 'Load earlier messages' }));
    await screen.findByRole('textbox', { name: 'Edit message' });
    expect(editor()?.value).toBe(draftText);
    expect(document.activeElement).not.toBe(editor());
    expect(screen.queryByRole('textbox', { name: 'Your unsaved edit' })).toBeNull();
  });

  it.each([true, false])('replaces an untouched edit after switching (old message loaded: %s)', async (loaded) => {
    const first = ownMessage();
    const second = { ...first, id: first.id + 1, body: 'Another message' };
    const history = vi.fn<DmApi['history']>()
      .mockResolvedValueOnce({ ok: true, value: { order: 'desc', messages: [second, first] } })
      .mockResolvedValue({ ok: true, value: { order: 'desc', messages: loaded ? [second, first] : [second] } });
    const { api } = fake({ history });
    const { rerender } = render(routes(api, 12));
    await ready();
    openEditor(messageRow(first.body));
    rerender(routes(api, 14));
    await ready();
    rerender(routes(api, 12));
    await ready();
    openEditor(messageRow(second.body));
    expect(screen.queryByRole('alertdialog')).toBeNull();
    expect(screen.queryByRole('textbox', { name: 'Your unsaved edit' })).toBeNull();
    expect(editor()?.value).toBe(second.body);
    expect(document.activeElement).toBe(editor());
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    rerender(routes(api, 14));
    await ready();
    rerender(routes(api, 12));
    await ready();
    expect(editor()).toBeNull();
    expect(api.edit).not.toHaveBeenCalled();
  });

  it.each([true, false])('asks before replacing a changed edit (old message loaded: %s)', async (loaded) => {
    const first = ownMessage();
    const second = { ...first, id: first.id + 1, body: 'Another message' };
    const history = vi.fn<DmApi['history']>()
      .mockResolvedValueOnce({ ok: true, value: { order: 'desc', messages: [second, first] } })
      .mockResolvedValue({ ok: true, value: { order: 'desc', messages: loaded ? [second, first] : [second] } });
    const { api } = fake({ history });
    const { rerender } = render(routes(api, 12));
    await ready();
    editMessage(messageRow(first.body));
    rerender(routes(api, 14));
    await ready();
    rerender(routes(api, 12));
    await ready();
    const oldEditor = screen.getByRole<HTMLTextAreaElement>('textbox', { name: loaded ? 'Edit message' : 'Your unsaved edit' });
    const startAnother = () => { openEditor(messageRow(second.body)); };

    startAnother();
    const ask = () => within(screen.getByRole('alertdialog', { name: 'Discard your edit?' }));
    expect(document.activeElement).toBe(ask().getByRole('button', { name: 'Discard' }));
    fireEvent.click(ask().getByRole('button', { name: 'Keep editing' }));
    expect(screen.queryByRole('alertdialog')).toBeNull();
    expect(oldEditor.value).toBe(draftText);
    expect(document.activeElement).toBe(oldEditor);

    startAnother();
    fireEvent.click(ask().getByRole('button', { name: 'Discard' }));
    expect(oldEditor.isConnected).toBe(false);
    expect(editor()?.value).toBe(second.body);
    expect(document.activeElement).toBe(editor());
    expect(api.edit).not.toHaveBeenCalled();
  });

  it.each([
    { what: 'opens the next edit once the save is done', ok: true, moved: false },
    { what: 'asks about the text when the save fails', ok: false, moved: false },
    { what: 'opens the next edit but leaves the focus in the message box', ok: true, moved: true },
    { what: 'keeps a failed edit without a question when the reader has moved on', ok: false, moved: true },
  ])('during a save: $what', async ({ ok, moved }) => {
    const first = ownMessage();
    const second = { ...first, id: first.id + 1, body: 'Another message' };
    const answer = later<Awaited<ReturnType<DmApi['edit']>>>();
    const { api } = fake({
      history: () => Promise.resolve({ ok: true, value: { order: 'desc', messages: [second, first] } }),
      edit: vi.fn(() => answer.promise),
    });
    render(routes(api, 12));
    const box = await ready();
    editMessage(messageRow(first.body));
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    const target = messageRow(second.body);
    openEditor(target);
    const wait = 'Saving your other edit. This one opens after it.';
    expect(target.getByText(wait).getAttribute('role')).toBe('status');
    expect(screen.queryByRole('alertdialog')).toBeNull();
    expect(editor()?.value).toBe(draftText);
    expect(document.activeElement).toBe(target.getByRole('button', { name: /^More actions/ }));
    if (moved) box.focus();
    await act(async () => {
      answer.resolve(ok ? { ok: true, value: { ...first, revision: 9, body: draftText } } : { ok: false, failure: 'network' });
      await answer.promise;
    });
    expect(screen.queryByText(wait)).toBeNull();
    expect(editor()?.value).toBe(ok ? second.body : draftText);
    const ask = screen.queryByRole('alertdialog');
    expect(ask !== null).toBe(!ok && !moved);
    expect(document.activeElement).toBe(moved ? box : ok ? editor() : within(ask as HTMLElement).getByRole('button', { name: 'Discard' }));
    expect(api.edit).toHaveBeenCalledOnce();
  });

  it.each(['stayed', 'scrolled', 'clicked', 'focused elsewhere'] as const)('returns focus after Save according to whether the DM reader %s', async (movement) => {
    const message = ownMessage();
    const answer = later<Awaited<ReturnType<DmApi['edit']>>>();
    const { api } = fake({ edit: vi.fn(() => answer.promise) });
    render(routes(api, 12));
    const composer = await ready();
    const row = messageRow(message.body);
    editMessage(row);
    const log = screen.getByRole('log', { name: 'Messages' });
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    if (movement === 'scrolled') {
      log.scrollTop = 200;
      fireEvent.scroll(log);
    }
    if (movement === 'clicked') fireEvent.click(log);
    if (movement === 'focused elsewhere') composer.focus();
    await act(async () => {
      answer.resolve({ ok: true, value: { ...message, body: draftText, revision: 9 } });
      await answer.promise;
    });
    const target = movement === 'stayed' ? row.getByRole('button', { name: /^More actions/ })
      : movement === 'focused elsewhere' ? composer : document.body;
    expect(editor()).toBeNull();
    expect(document.activeElement).toBe(target);
  });

  it('ends the question with a save from the editor, and with Escape leaves the editor open', async () => {
    const first = ownMessage();
    const second = { ...first, id: first.id + 1, body: 'Another message' };
    const { api } = fake({
      history: () => Promise.resolve({ ok: true, value: { order: 'desc', messages: [second, first] } }),
      edit: vi.fn(() => later<Awaited<ReturnType<DmApi['edit']>>>().promise),
    });
    render(routes(api, 12));
    await ready();
    editMessage(messageRow(first.body));
    openEditor(messageRow(second.body));
    fireEvent.keyDown(screen.getByRole('button', { name: 'Discard' }), { key: 'Escape' });
    expect(screen.queryByRole('alertdialog')).toBeNull();
    expect(editor()?.value).toBe(draftText);
    expect(document.activeElement).toBe(editor());
    openEditor(messageRow(second.body));
    expect(screen.getByRole('alertdialog')).toBeDefined();
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    expect(screen.queryByRole('alertdialog')).toBeNull();
    expect(editor()?.value).toBe(draftText);
  });

  it.each([true, false])('returns focus when discarding an unavailable edit (can write: %s)', async (canWrite) => {
    const original = ownMessage();
    const removed = { ...original, revision: 8, body: removedBody, removed: true };
    const history = vi.fn<DmApi['history']>()
      .mockResolvedValueOnce({ ok: true, value: { order: 'desc', messages: [original] } })
      .mockResolvedValue({ ok: true, value: { order: 'desc', messages: [removed] } });
    const f = fake({ history });
    const { rerender } = render(routes(f.api, 12));
    await ready();
    editMessage();
    rerender(routes(f.api, 14));
    await ready();
    rerender(routes(f.api, 12));
    const composer = await ready();
    if (!canWrite) {
      act(() => { f.frames({ type: 'snapshot', snapshot: { ...snapshot(), dms_enabled: false } }); });
      expect(composer.isConnected).toBe(false);
    }
    const discard = screen.getByRole('button', { name: 'Discard edit' });
    discard.focus();
    fireEvent.click(discard);
    expect(screen.queryByRole('textbox', { name: 'Your unsaved edit' })).toBeNull();
    expect(document.activeElement).toBe(canWrite ? composer : screen.getByRole('log', { name: 'Messages' }));
  });

  it.each([
    ['saved', null],
    ['rate_limited', 'You are sending too fast. Wait a moment.'],
    ['network', 'Could not confirm the save. Your edit is kept.'],
  ] as const)('handles a %s save result after switching away', async (outcome, line) => {
    const reply = later<Awaited<ReturnType<DmApi['edit']>>>();
    const retry = later<Awaited<ReturnType<DmApi['edit']>>>();
    const edit = vi.fn<DmApi['edit']>().mockReturnValueOnce(reply.promise).mockReturnValueOnce(retry.promise);
    const { api } = fake({ edit });
    const { rerender } = render(routes(api, 12));
    await ready();
    editMessage();
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    expect(edit).toHaveBeenCalledOnce();
    rerender(routes(api, 14));
    await ready();
    await act(async () => {
      reply.resolve(outcome === 'saved'
        ? { ok: true, value: { ...ownMessage(), body: draftText } }
        : { ok: false, failure: outcome });
      await reply.promise;
    });
    rerender(routes(api, 12));
    await ready();
    if (line === null) {
      expect(editor()).toBeNull();
      return;
    }
    expect(editor()?.value).toBe(draftText);
    expect(screen.getByRole('alert').textContent).toBe(line);
    if (outcome === 'network') {
      fireEvent.change(screen.getByRole('textbox', { name: 'Edit message' }), { target: { value: 'Changed again' } });
    } else {
      fireEvent.click(screen.getByRole('button', { name: 'Save' }));
      expect(edit).toHaveBeenCalledTimes(2);
      expect(editor()?.readOnly).toBe(true);
    }
    expect(screen.queryByRole('alert')).toBeNull();
  });
});

describe('DM draft files', () => {
  it('subscribes before the composer can receive its first input', () => {
    const draft = dmDraft(null, 12);
    const subscribe = vi.spyOn(draft, 'subscribe');
    const send = vi.fn(() => true);
    let subscribedAtCommit = false;
    function Page() {
      useLayoutEffect(() => { subscribedAtCommit = subscribe.mock.calls.length > 0; }, []);
      return <DmComposer name="Grace" draft={draft} onSend={send} />;
    }
    render(<Page />);
    expect(subscribedAtCommit).toBe(true);
    fireEvent.change(screen.getByRole('textbox', { name: 'Message to Grace' }), { target: { value: 'a' } });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    expect(send).toHaveBeenCalledExactlyOnceWith('a', []);
  });

  const refusals = {
    network: ['ready', false, 'a failed read can recover'],
    unsupported: ['unsupported', false, 'one bare 404 does not prove access is gone'],
    not_found: ['not_found', false, 'a missing resource does not revoke the sign-in'],
    unavailable: ['ready', false, 'a peer refusal only concerns that peer'],
    dms_off: ['ready', false, 'direct messages can turn back on'],
    rate_limited: ['ready', false, 'the limit expires'],
    file_not_attachable: ['ready', false, 'the refusal only concerns submitted files'],
    not_sent: ['ready', false, 'there was no request'],
    refused: ['ready', false, 'a refusal without an access decision can recover'],
    unauthorized: ['revoked', true, 'the sign-in is no longer valid'],
    forbidden: ['forbidden', false, 'the next inbox read can restore DM access'],
    own_sign_in_required: ['own_sign_in_required', true, 'this credential cannot use DMs'],
  } as const satisfies Record<DmFailure, readonly [InboxStatus, boolean, string]>;

  type DraftEvent = DmFailure | 'loading' | 'failed' | 'ready' | 'off';
  const draftLifetime: readonly (readonly [DraftEvent, InboxStatus, boolean, string])[] = [
    ['loading', 'loading', false, 'access is still being checked'],
    ['failed', 'failed', false, 'no initial read succeeded yet'],
    ['ready', 'ready', false, 'the inbox loaded'],
    ['off', 'ready', false, 'the inbox loaded with sending off'],
    ...(Object.keys(refusals) as DmFailure[]).map((failure) => [failure, ...refusals[failure]] as const),
  ];

  it.each(draftLifetime)('handles draft lifetime for %s (%s, clears %s): %s', async (event, status, ends) => {
    const initial = later<DmResult<ReturnType<typeof snapshot>>>();
    const f = fake({
      snapshot: vi.fn<DmApi['snapshot']>().mockReturnValue(initial.promise),
      uploadFile: vi.fn<DmApi['uploadFile']>().mockResolvedValue(uploaded('kept.txt')),
    });
    let dm: ReturnType<typeof useDm> = null;
    function Probe() {
      const access = useContext(DmContext);
      const current = useDm();
      useLayoutEffect(() => { dm = current; }, [current]);
      return <output>{typeof access === 'string' ? access : current?.inbox.state.status}</output>;
    }
    const currentDraft = () => {
      if (dm === null) throw new Error('DM access missing');
      return dm.drafts.forConversation(12);
    };
    render(<DmProvider scope={scope} me={me} api={f.api}><Probe /></DmProvider>);
    const before = currentDraft();
    before.setText('Keep these words');
    before.add([new File(['x'], 'kept.txt')]);
    const edit = { id: ownMessage().id, text: draftText, original: ownMessage().body, lastSent: null, saving: false, failure: null };
    before.setEdit(null, edit);
    if (event !== 'loading') {
      const readyInbox = { ok: true, value: snapshot() } as const;
      const result: DmResult<ReturnType<typeof snapshot>> =
        event === 'off' ? { ok: true, value: { ...snapshot(), dms_enabled: false } }
          : event === 'ready' ? readyInbox
            : { ok: false, failure: event === 'failed' ? 'network' : event };
      if (status === 'ready' && !result.ok) {
        await act(async () => { initial.resolve(readyInbox); await initial.promise; });
        vi.mocked(f.api.snapshot).mockResolvedValueOnce(result);
        await act(async () => { f.frames({ type: 'poll' }); await Promise.resolve(); });
      } else {
        await act(async () => { initial.resolve(result); await initial.promise; });
      }
    }
    expect((await screen.findByText(status, { selector: 'output' })).textContent).toBe(status);
    const after = status === 'forbidden' ? before : currentDraft();
    expect(after.get().text).toBe(ends ? '' : 'Keep these words');
    expect(after.get().files).toHaveLength(ends ? 0 : 1);
    expect(after.getEdit()).toBe(ends ? null : edit);
  });
  it('keeps the draft text and uploaded file together across a switch', async () => {
    const f = fake({ uploadFile: vi.fn<DmApi['uploadFile']>().mockResolvedValue(uploaded('agenda.pdf')) });
    const { rerender } = render(routes(f.api, 12));
    fireEvent.change(await ready(), { target: { value: 'For our meeting' } });
    pick('agenda.pdf');
    await screen.findByRole('button', { name: 'Remove agenda.pdf' });

    rerender(routes(f.api, 14));
    expect((await ready()).value).toBe('');
    expect(screen.queryByRole('button', { name: 'Remove agenda.pdf' })).toBeNull();
    rerender(routes(f.api, 12));
    expect((await ready()).value).toBe('For our meeting');
    expect(screen.getByRole('button', { name: 'Remove agenda.pdf' })).toBeDefined();
  });

  it('keeps drafts in memory when the provider uses an injected API', async () => {
    const { api } = fake({ uploadFile: vi.fn<DmApi['uploadFile']>().mockResolvedValue(uploaded('memory-only.txt')) });
    const storage = vi.spyOn(Storage.prototype, 'setItem');
    const { rerender } = render(routes(api, 12));
    fireEvent.change(await ready(), { target: { value: 'Only in this draft' } });
    pick('memory-only.txt');
    await screen.findByRole('button', { name: 'Remove memory-only.txt' });
    rerender(routes(api, 14));
    rerender(routes(api, 12));
    await ready();
    expect(storage).not.toHaveBeenCalled();
  });

  it('lets two files finish independently when chosen one after the other', async () => {
    const first = later<Awaited<ReturnType<DmApi['uploadFile']>>>();
    const uploadFile = vi.fn<DmApi['uploadFile']>()
      .mockReturnValueOnce(first.promise)
      .mockResolvedValueOnce(uploaded('second.txt', 42));
    render(routes(fake({ uploadFile }).api, 12));
    await ready();
    pick('first.txt');
    pick('second.txt');
    await screen.findByRole('button', { name: 'Remove second.txt' });
    expect(uploadFile.mock.calls[0]?.[4].aborted).toBe(false);
    await act(async () => { first.resolve(uploaded('first.txt')); await first.promise; });
    const list = within(screen.getByRole('list', { name: 'Attached files' }));
    expect(list.getByRole('button', { name: 'Remove first.txt' })).toBeDefined();
    expect(list.getByRole('button', { name: 'Remove second.txt' })).toBeDefined();
  });

  it.each(['success', 'failure'] as const)('shows a background upload’s %s when the conversation is reopened', async (outcome) => {
    const answer = later<Awaited<ReturnType<DmApi['uploadFile']>>>();
    const uploadFile = vi.fn<DmApi['uploadFile']>().mockReturnValue(answer.promise);
    const { api } = fake({ uploadFile });
    const { rerender } = render(routes(api, 12));
    const first = await ready();
    pick('background.txt');
    fireEvent.change(first, { target: { value: 'Still here' } });
    rerender(routes(api, 14));
    await ready();
    expect(uploadFile.mock.calls[0]?.[4].aborted).toBe(false);
    await act(async () => {
      answer.resolve(outcome === 'success' ? uploaded('background.txt') : { ok: false, failure: 'network' });
      await answer.promise;
    });
    expect(screen.queryByText('background.txt', { exact: true })).toBeNull();
    rerender(routes(api, 12));
    await ready();
    if (outcome === 'success') {
      expect(screen.getByRole('button', { name: 'Remove background.txt' })).toBeDefined();
    } else {
      const row = screen.getByText('background.txt', { exact: true }).closest('li');
      expect(row?.textContent).toContain('Upload failed. Try again.');
    }
  });

  it.each(['sign-out', 'account', 'server'] as const)('clears text and files at %s and ignores a late upload', async (change) => {
    const answer = later<Awaited<ReturnType<DmApi['uploadFile']>>>();
    const uploadFile = vi.fn<DmApi['uploadFile']>()
      .mockResolvedValueOnce(uploaded('private.txt'))
      .mockReturnValueOnce(answer.promise);
    const f = fake({ uploadFile });
    const { rerender } = render(routes(f.api, 12));
    fireEvent.change(await ready(), { target: { value: 'Private words' } });
    editMessage();
    pick('private.txt');
    await screen.findByRole('button', { name: 'Remove private.txt' });
    pick('late.txt');

    if (change === 'sign-out') {
      rerender(<></>);
    } else {
      rerender(<DmProvider api={f.api} scope={change === 'server' ? 'https://b.example|3' : scope} me={change === 'account' ? me + 1 : me}><DmRoute conversationId={12} /></DmProvider>);
      expect((await ready()).value).toBe('');
    }
    expect(uploadFile.mock.calls[1]?.[4].aborted).toBe(true);
    await act(async () => { answer.resolve(uploaded('late.txt', 42)); await answer.promise; });
    rerender(routes(f.api, 12));
    expect((await ready()).value).toBe('');
    expect(screen.queryByRole('list', { name: 'Attached files' })).toBeNull();
    expect(editor()).toBeNull();
  });

  it('drops the draft immediately when DM access disappears and returns with the same sign-in', async () => {
    const answer = later<Awaited<ReturnType<DmApi['uploadFile']>>>();
    const uploadFile = vi.fn<DmApi['uploadFile']>()
      .mockResolvedValueOnce(uploaded('hidden.txt'))
      .mockReturnValueOnce(answer.promise);
    const { api } = fake({ uploadFile });
    const { rerender } = render(<Access api={api} allowed />);
    fireEvent.change(await ready(), { target: { value: 'Private words' } });
    editMessage();
    pick('hidden.txt');
    await screen.findByRole('button', { name: 'Remove hidden.txt' });
    pick('late.txt');
    rerender(<Access api={api} allowed={false} />);
    expect(uploadFile.mock.calls[1]?.[4].aborted).toBe(true);
    await act(async () => { answer.resolve(uploaded('late.txt', 42)); await answer.promise; });
    rerender(<Access api={api} allowed />);
    expect((await ready()).value).toBe('');
    expect(screen.queryByRole('list', { name: 'Attached files' })).toBeNull();
    expect(editor()).toBeNull();
  });

  it('shares one upload across overlapping views and ignores a cancelled attempt after retry', async () => {
    const first = later<Awaited<ReturnType<DmApi['uploadFile']>>>();
    const retry = later<Awaited<ReturnType<DmApi['uploadFile']>>>();
    const uploadFile = vi.fn<DmApi['uploadFile']>().mockReturnValueOnce(first.promise).mockReturnValueOnce(retry.promise);
    const { api } = fake({ uploadFile });
    const page = (overlap: boolean) => (
      <DmProvider api={api} scope={scope} me={me}>
        <div hidden={overlap}><DmRoute conversationId={12} /></div>
        {overlap ? <DmRoute conversationId={12} /> : null}
      </DmProvider>
    );
    const { rerender } = render(page(false));
    await ready();
    pick('shared.txt');
    rerender(page(true));
    await ready();
    expect(uploadFile).toHaveBeenCalledOnce();

    fireEvent.click(screen.getByRole('button', { name: 'Cancel upload of shared.txt' }));
    expect(uploadFile.mock.calls[0]?.[4].aborted).toBe(true);
    fireEvent.click(screen.getByRole('button', { name: 'Retry upload of shared.txt' }));
    expect(uploadFile).toHaveBeenCalledTimes(2);
    expect(uploadFile.mock.calls[1]?.slice(0, 4)).toEqual(uploadFile.mock.calls[0]?.slice(0, 4));
    await act(async () => { first.resolve(uploaded('stale.txt')); await first.promise; });
    expect(screen.queryByText('stale.txt', { exact: true })).toBeNull();
    expect(screen.getByRole('status', { name: 'Uploading shared.txt' })).toBeDefined();

    await act(async () => { retry.resolve(uploaded('shared.txt', 42)); await retry.promise; });
    expect(screen.getAllByRole('button', { name: 'Remove shared.txt' })).toHaveLength(1);
  });

  it('honors the server limit and gives a slot back when a file is removed', async () => {
    const uploadFile = vi.fn<DmApi['uploadFile']>().mockImplementation((_id, name) =>
      Promise.resolve(uploaded(name, Number(name.split('.')[0]))),
    );
    render(routes(fake({ uploadFile }).api, 12));
    await ready();
    for (let id = 1; id <= 10; id++) {
      const name = `${String(id)}.txt`;
      pick(name);
      await screen.findByRole('button', { name: `Remove ${name}` });
    }
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Attach' }).disabled).toBe(true);
    pick('11.txt');
    expect(uploadFile).toHaveBeenCalledTimes(10);
    fireEvent.click(screen.getByRole('button', { name: 'Remove 1.txt' }));
    pick('11.txt');
    expect(await screen.findByRole('button', { name: 'Remove 11.txt' })).toBeDefined();
    expect(uploadFile).toHaveBeenCalledTimes(11);
  });

  it('names every file over the limit when they are chosen together', async () => {
    const uploadFile = vi.fn<DmApi['uploadFile']>().mockImplementation((_id, name) =>
      Promise.resolve(uploaded(name, Number(name.split('.')[0]))),
    );
    const { api } = fake({ uploadFile });
    const { rerender } = render(routes(api, 12));
    await ready();
    pick(...Array.from({ length: 13 }, (_, index) => `${String(index + 1)}.txt`));
    await screen.findByRole('button', { name: 'Remove 10.txt' });
    expect(uploadFile).toHaveBeenCalledTimes(10);
    rerender(routes(api, 14));
    await ready();
    expect(screen.queryByRole('alert')).toBeNull();
    rerender(routes(api, 12));
    const warning = await screen.findByRole('alert');
    expect(warning.textContent).toContain('Only 10 files can be attached to one message.');
    for (const name of ['11.txt', '12.txt', '13.txt']) expect(warning.textContent).toContain(name);
  });

  it.each([
    ['with a limit', () => Response.json({ code: 'file_too_large', message: 'a file may be at most 10485760 bytes' }, { status: 413 }), 'big.zip is too large: this server takes files up to 10 MB.'],
    ['without a limit', () => new Response(null, { status: 413 }), 'big.zip is too large for this server.'],
  ])('names a file the server rejected as too large (%s) and offers Remove', async (_answer, response, line) => {
    vi.spyOn(dmTransport, 'upload').mockResolvedValue({ kind: 'reply', res: response() });
    const { uploadFile } = createDmSession().api;
    render(routes(fake({ uploadFile }).api, 12));
    await ready();
    pick('big.zip');
    expect((await screen.findByRole('alert')).textContent).toBe(line);
    expect(screen.queryByRole('button', { name: 'Retry upload of big.zip' })).toBeNull();
    expect(screen.getByRole('button', { name: 'Remove big.zip' })).toBeDefined();
  });

  it.each([
    ['body', () => Response.json({ code: 'rate_limited', message: 'retry in 17 seconds', retry_after_seconds: 17 }, { status: 429 })],
    ['header', () => new Response(null, { status: 429, headers: { 'Retry-After': '17' } })],
  ])('names a rate-limited upload and waits for Retry-After from the %s', async (_source, response) => {
    const upload = vi.spyOn(dmTransport, 'upload')
      .mockResolvedValueOnce({ kind: 'reply', res: response() })
      .mockResolvedValueOnce({ kind: 'reply', res: Response.json(uploaded('later.txt').value) });
    const { uploadFile } = createDmSession().api;
    render(routes(fake({ uploadFile }).api, 12));
    await ready();
    vi.useFakeTimers();
    try {
      await act(async () => { pick('later.txt'); await Promise.resolve(); });
      expect(screen.getByRole('alert').textContent).toBe('later.txt: Too many uploads. Try again in 17 seconds.');
      await act(async () => { await vi.advanceTimersByTimeAsync(16_999); });
      expect(screen.queryByRole('button', { name: 'Retry upload of later.txt' })).toBeNull();
      await act(async () => { await vi.advanceTimersByTimeAsync(1); });
      fireEvent.click(screen.getByRole('button', { name: 'Retry upload of later.txt' }));
      expect(upload).toHaveBeenCalledTimes(2);
      await act(() => Promise.resolve());
    } finally {
      vi.useRealTimers();
    }
  });

  it('keeps DM access when the server has disabled only uploads', async () => {
    vi.spyOn(dmTransport, 'upload').mockResolvedValue({ kind: 'reply', res: Response.json({
      code: 'uploads_disabled', message: 'file uploads are disabled on this server',
    }, { status: 403 }) });
    const session = createDmSession();
    render(routes(fake({ uploadFile: session.api.uploadFile }).api, 12));
    const box = await ready();
    fireEvent.change(box, { target: { value: 'Keep these words' } });
    pick('disabled.txt');
    expect((await screen.findByRole('alert')).textContent).toBe('disabled.txt: File uploads are disabled on this server.');
    expect(session.refusal()).toBeNull();
    expect(box.value).toBe('Keep these words');
  });

  it('uses the channel upload words for every refusal of the server', async () => {
    // Both upload routes, including their route guards. Some answers can only
    // come from one route. The channel's composer takes its line from the same
    // function; fileSize.test.ts holds the words themselves.
    const refusals = [
      [400, 'files_require_auth', 'files require authentication'],
      [400, 'dm_require_auth', 'direct messages need authentication to be on'],
      [400, 'invalid_request', 'conversation id must be a positive integer'],
      [400, 'invalid_filename', 'exactly one filename is required'],
      [400, 'upload_interrupted', 'the upload was not received in full'],
      [403, 'contact_unavailable', "this person can't be messaged right now"],
      [403, 'bot_disabled', 'this bot is disabled'],
      [403, 'bot_route', 'this route is not open to a server bot'],
      [403, 'dms_off', 'direct messages are turned off'],
      [403, 'forbidden', 'agents cannot use files'],
      [403, 'guest_not_allowed', 'a guest cannot do this'],
      [403, 'own_sign_in_required', 'direct messages need your own sign-in'],
      [403, 'preview_read_only', 'this route cannot be read in preview'],
      [403, 'setup_incomplete', 'this credential is for finishing setup only'],
      [403, 'channel_announcement_only', 'Posting is restricted in this channel. Ask a channel manager or operator if you need to post.'],
      [403, 'uploads_disabled', 'file uploads are disabled on this server'],
      [404, 'channel_not_found', 'channel not found'],
      [404, 'dm_not_found', 'conversation not found'],
      [409, 'channel_archived', 'the channel is archived'],
      [409, 'channel_mismatch', 'the channel name now resolves to another channel'],
      [409, 'temporary_room_not_allowed', 'this cannot be done in a temporary room'],
      [413, 'file_too_large', 'a file may be at most 10485760 bytes'],
      [415, 'unsupported_media_type', 'an agent may upload only image/png, image/jpeg or image/webp, and the bytes must be a file of the declared type'],
      [429, 'upload_quota_exceeded', 'the account has reached its upload storage limit'],
      [429, 'rate_limited', 'too many uploads'],
      [500, 'internal_error', 'internal server error'],
    ] as const;
    const name = 'notes.txt';
    const upload = vi.spyOn(dmTransport, 'upload');
    for (const [status, code, message] of refusals) {
      const wait = code === 'rate_limited' ? 17 : undefined;
      const headers = wait === undefined ? undefined : { 'Retry-After': String(wait) };
      upload.mockResolvedValueOnce({ kind: 'reply', res: Response.json({ code, message }, { status, headers }) });
      const draft = dmDraft(createDmSession().api, 12, draftText);
      try {
        draft.add([new File(['x'], name)]);
        await waitFor(() => { expect(draft.get().files[0]?.status).toBe('failed'); });
        const line = uploadRefusalLine(name, code, message, wait);
        expect.soft(draft.get().files[0], code).toMatchObject({ error: line, retryable: wait === undefined && code !== 'file_too_large' });
        const file = draft.get().files[0];
        if (code === 'upload_quota_exceeded' && file !== undefined) {
          upload.mockResolvedValueOnce({ kind: 'reply', res: Response.json(uploaded(name).value, { status: 201 }) });
          draft.retry(file.key);
          await waitFor(() => { expect(draft.get().files[0]?.status).toBe('ready'); });
        }
        if (file !== undefined) draft.remove(file.key);
        expect(draft.get()).toMatchObject({ text: draftText, files: [] });
      } finally {
        draft.stop();
      }
    }
    // The file transport handles a rejected sign-in before either composer.
    expect(failureOf(401, 'unauthenticated')).toBe('unauthorized');
    expect(failureOf(429, 'upload_quota_exceeded')).toBe('refused');
    expect(failureOf(429, undefined)).toBe('rate_limited');
    expect(failureOf(429, 'rate_limited')).toBe('rate_limited');
    expect(failureOf(429, 'some_other_dm_budget')).toBe('rate_limited');
  });

  it('hands a focused Cancel over to the file that finished uploading', async () => {
    const answer = later<Awaited<ReturnType<DmApi['uploadFile']>>>();
    const second = later<Awaited<ReturnType<DmApi['uploadFile']>>>();
    const uploadFile = vi.fn<DmApi['uploadFile']>().mockReturnValueOnce(answer.promise).mockReturnValueOnce(second.promise);
    render(routes(fake({ uploadFile }).api, 12));
    const box = await ready();
    pick('agenda.txt');
    screen.getByRole('button', { name: 'Cancel upload of agenda.txt' }).focus();
    await act(async () => { answer.resolve(uploaded('agenda.txt')); await answer.promise; });
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Remove agenda.txt' }));
    pick('notes.txt');
    screen.getByRole('button', { name: 'Cancel upload of notes.txt' }).focus();
    box.focus();
    await act(async () => { second.resolve(uploaded('notes.txt', 42)); await second.promise; });
    expect(document.activeElement).toBe(box);
  });

  it('moves focus to the next Remove and then to the message box', async () => {
    const uploadFile = vi.fn<DmApi['uploadFile']>().mockResolvedValueOnce(uploaded('first.txt')).mockResolvedValueOnce(uploaded('next.txt', 42));
    render(routes(fake({ uploadFile }).api, 12));
    const box = await ready();
    pick('first.txt', 'next.txt');
    const first = await screen.findByRole('button', { name: 'Remove first.txt' });
    const next = screen.getByRole('button', { name: 'Remove next.txt' });
    first.focus();
    fireEvent.click(first);
    expect(document.activeElement).toBe(next);
    fireEvent.click(next);
    expect(document.activeElement).toBe(box);
  });

  it('ends uploads when DMs turn off and keeps completed files with the text', async () => {
    const answer = later<Awaited<ReturnType<DmApi['uploadFile']>>>();
    const uploadFile = vi.fn<DmApi['uploadFile']>()
      .mockResolvedValueOnce(uploaded('kept.txt'))
      .mockReturnValueOnce(answer.promise);
    let enabled = true;
    const f = fake({
      uploadFile,
      snapshot: vi.fn<DmApi['snapshot']>().mockImplementation(() => Promise.resolve({ ok: true, value: { ...snapshot(), dms_enabled: enabled } })),
    });
    render(routes(f.api, 12));
    const box = await ready();
    fireEvent.change(box, { target: { value: 'Still here' } });
    pick('kept.txt');
    await screen.findByRole('button', { name: 'Remove kept.txt' });
    pick('late.txt');

    enabled = false;
    act(() => { f.frames({ type: 'settings' }); });
    await waitFor(() => { expect(box.isConnected).toBe(false); });
    expect(uploadFile.mock.calls[1]?.[4].aborted).toBe(true);
    await act(async () => { answer.resolve(uploaded('late.txt', 42)); await answer.promise; });
    enabled = true;
    act(() => { f.frames({ type: 'settings' }); });
    expect((await ready()).value).toBe('Still here');
    expect(screen.getByRole('button', { name: 'Remove kept.txt' })).toBeDefined();
    expect(screen.getByRole('button', { name: 'Retry upload of late.txt' }).closest('li')?.textContent).toContain('Upload cancelled.');
  });

  it('blocks both send controls during an upload and sends only that conversation’s files', async () => {
    const slow = later<Awaited<ReturnType<DmApi['uploadFile']>>>();
    const uploadFile = vi.fn<DmApi['uploadFile']>()
      .mockReturnValueOnce(slow.promise)
      .mockResolvedValueOnce(uploaded('other.txt', 42));
    const send = vi.fn<DmApi['send']>().mockImplementation((id, request) => Promise.resolve({
      ok: true, message: { ...ownMessage(), conversation_id: id, body: request.body, file_ids: request.file_ids },
    }));
    const { api } = fake({ uploadFile, send });
    const { rerender } = render(routes(api, 12));
    const first = await ready();
    fireEvent.change(first, { target: { value: 'First message' } });
    pick('first.txt');
    const sendButton = () => screen.getByRole<HTMLButtonElement>('button', { name: 'Send' });
    expect(sendButton().disabled).toBe(true);
    fireEvent.keyDown(first, { key: 'Enter' });
    fireEvent.submit(first.closest('form') as HTMLFormElement);
    expect(send).not.toHaveBeenCalled();

    rerender(routes(api, 14));
    await ready();
    pick('other.txt');
    await screen.findByRole('button', { name: 'Remove other.txt' });
    fireEvent.click(sendButton());
    const other = send.mock.calls[0];
    expect(other?.[1].client_nonce).toMatch(/^[A-Za-z0-9_-]+$/);
    expect(other).toStrictEqual([14, { body: 'other.txt', file_ids: [42], client_nonce: other?.[1].client_nonce }]);
    await act(async () => { slow.resolve(uploaded('first.txt')); await slow.promise; });
    rerender(routes(api, 12));
    await screen.findByRole('button', { name: 'Remove first.txt' });
    fireEvent.click(sendButton());
    const own = send.mock.calls[1];
    expect(own?.[1].client_nonce).toMatch(/^[A-Za-z0-9_-]+$/);
    expect(own).toStrictEqual([12, { body: 'First message', file_ids: [41], client_nonce: own?.[1].client_nonce }]);
    await waitFor(() => { expect(screen.queryByRole('button', { name: 'Remove first.txt' })).toBeNull(); });
  });

  it('shows the server’s refusal and keeps the text when the file is removed', async () => {
    const send = vi.fn<DmApi['send']>()
      .mockResolvedValueOnce({ ok: false, failure: failureOf(409, 'dm_file_not_attachable') })
      .mockResolvedValueOnce({ ok: true, message: { ...ownMessage(), body: 'Keep these words', file_ids: undefined } });
    const { api } = fake({ send, uploadFile: vi.fn<DmApi['uploadFile']>().mockResolvedValue(uploaded('expired.txt')), fileMeta: still('expired.txt') });
    render(routes(api, 12));
    fireEvent.change(await ready(), { target: { value: 'Keep these words' } });
    pick('expired.txt');
    await screen.findByRole('button', { name: 'Remove expired.txt' });
    const sendButton = screen.getByRole('button', { name: 'Send' });
    fireEvent.click(sendButton);

    expect((await screen.findByRole('alert')).textContent).toBe('Check expired.txt. The server refused an attachment.');
    fireEvent.click(screen.getByRole('button', { name: 'Remove expired.txt' }));
    expect((await ready()).value).toBe('Keep these words');
    fireEvent.click(sendButton);
    const request = send.mock.calls[1]?.[1];
    expect(request?.client_nonce).toMatch(/^[A-Za-z0-9_-]+$/);
    expect(request).toStrictEqual({ body: 'Keep these words', client_nonce: request?.client_nonce });
    expect(request?.client_nonce).not.toBe(send.mock.calls[0]?.[1].client_nonce);
    await act(() => Promise.resolve());
  });

  it.each(['', '  '])('restores just the typed text (%j) after a files-only send is refused', async (typed) => {
    const send = vi.fn<DmApi['send']>().mockResolvedValue({ ok: false, failure: 'file_not_attachable' });
    const { api } = fake({ send, uploadFile: vi.fn<DmApi['uploadFile']>().mockResolvedValue(uploaded('expired.txt')), fileMeta: still('expired.txt') });
    render(routes(api, 12));
    const box = await ready();
    fireEvent.change(box, { target: { value: typed } });
    pick('expired.txt');
    await screen.findByRole('button', { name: 'Remove expired.txt' });
    const sendButton = screen.getByRole<HTMLButtonElement>('button', { name: 'Send' });
    fireEvent.click(sendButton);
    expect(send.mock.calls[0]?.[1].body).toBe('expired.txt');
    expect((await screen.findByRole('alert')).textContent).toBe('Check expired.txt. The server refused an attachment.');
    expect(box.value).toBe(typed);
    fireEvent.click(screen.getByRole('button', { name: 'Remove expired.txt' }));
    expect(box.value).toBe(typed);
    expect(sendButton.disabled).toBe(true);
  });

  it.each(['First message', ''])('keeps a newer draft when an earlier file send with text %j is refused', async (typed) => {
    const answer = later<Awaited<ReturnType<DmApi['send']>>>();
    const { api } = fake({
      send: vi.fn<DmApi['send']>().mockReturnValue(answer.promise),
      uploadFile: vi.fn<DmApi['uploadFile']>().mockResolvedValue(uploaded('first.txt', 45)),
      fileMeta: still('first.txt', 45),
    });
    render(routes(api, 12));
    const box = await ready();
    fireEvent.change(box, { target: { value: typed } });
    pick('first.txt');
    await screen.findByRole('button', { name: 'Remove first.txt' });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    fireEvent.change(box, { target: { value: 'Newer draft' } });
    await act(async () => { answer.resolve({ ok: false, failure: 'file_not_attachable' }); await answer.promise; });

    const log = within(screen.getByRole('log', { name: 'Messages' }));
    expect(log.getByRole('alert').textContent).toBe('The server refused an attachment. Check first.txt.');
    expect(log.getByText(typed || 'first.txt')).toBeDefined();
    const edit = log.getByRole<HTMLButtonElement>('button', { name: 'Edit draft' });
    expect(edit.disabled).toBe(true);
    expect(box.value).toBe('Newer draft');
    fireEvent.change(box, { target: { value: '' } });
    edit.focus();
    fireEvent.click(edit);
    expect(box.value).toBe(typed);
    expect(document.activeElement).toBe(box);
    expect(screen.getByRole('button', { name: 'Remove first.txt' })).toBeDefined();
  });
});

describe('DM owners across a reload', () => {
  const memory = { principal: me, scope, conversation: 12 };

  it('restores typed text, uploaded ids and the edit base without restarting an upload', async () => {
    const onWay = later<Awaited<ReturnType<DmApi['uploadFile']>>>();
    const uploadFile = vi.fn<DmApi['uploadFile']>().mockResolvedValueOnce(uploaded('kept.txt')).mockReturnValueOnce(onWay.promise);
    const fileMeta = vi.fn<DmApi['fileMeta']>().mockResolvedValue(uploaded('kept.txt'));
    const { api } = fake({ uploadFile, fileMeta });
    const before = dmDraft(api, 12, '', memory);
    before.setText(draftText);
    before.add([new File(['private contents'], 'kept.txt'), new File(['still uploading'], 'late.txt')]);
    await Promise.resolve();
    before.setEdit(null, { id: 52, text: 'Edited text', original: 'Edit base', lastSent: 'Edited text', saving: true, failure: null });
    before.stop();
    expect(uploadFile.mock.calls[1]?.[4].aborted).toBe(true);
    onWay.resolve(uploaded('late.txt', 42));
    await onWay.promise;

    const after = dmDraft(api, 12, '', memory);
    expect(after.get().text).toBe(draftText);
    expect(after.getEdit()).toEqual({ id: 52, text: 'Edited text', original: 'Edit base', lastSent: null, saving: false, failure: null });
    expect(after.get().files).toMatchObject([{ uploaded: { id: 41 } }]);
    after.resolveFiles();
    after.resolveFiles();
    await Promise.resolve();
    expect(fileMeta).toHaveBeenCalledExactlyOnceWith(12, 41);
    expect(after.get().files).toMatchObject([{ uploaded: { id: 41, filename: 'kept.txt' } }]);
    expect(uploadFile).toHaveBeenCalledTimes(2);
    expect(loadDmStored(me, scope)?.drafts['12']?.fileIds).toEqual([41]);
    expect(window.sessionStorage.getItem('conch.web.drafts')).not.toMatch(/kept\.txt|late\.txt|private contents/);
    after.forget();
    expect(loadDmStored(me, scope)).toBeUndefined();
  });

  it('restores failed and interrupted sends with their exact nonce and settles delivered history', () => {
    const before = pendingSends(memory);
    const at = '2026-12-20T09:00:00.000Z';
    before.update(() => [
      { nonce: 'interrupted', at, body: 'sent.txt', draftText: '', files: [uploaded('sent.txt').value], status: 'sending' },
      { nonce: 'failed', at, body: 'Keep these words', draftText: 'Keep these words', files: [], status: 'failed', failure: 'rate_limited' },
    ]);
    before.stop();
    before.update(() => []);
    const after = pendingSends(memory);
    expect(after.get()).toMatchObject([
      { nonce: 'interrupted', status: 'unconfirmed', body: 'sent.txt', draftText: '', files: [{ id: 41 }] },
      { nonce: 'failed', status: 'failed', body: 'Keep these words' },
    ]);
    expect(after.get().every(canRetrySend)).toBe(true);
    expect(loadDmStored(me, scope)?.pending['12']?.[0]).toMatchObject({ body: 'sent.txt', fileIds: [41] });
    after.update((held) => settle(held, [{ ...ownMessage(), client_nonce: 'interrupted' }]));
    expect(pendingSends(memory).get().map((send) => send.nonce)).toEqual(['failed']);
  });

  it('waits for the restored file name before sending a files-only draft', async () => {
    const metadata = later<Awaited<ReturnType<DmApi['fileMeta']>>>();
    const { api } = fake({
      uploadFile: vi.fn<DmApi['uploadFile']>().mockResolvedValue(uploaded('agenda.pdf')),
      fileMeta: vi.fn<DmApi['fileMeta']>().mockReturnValue(metadata.promise),
    });
    const before = dmDraft(api, 12, '', memory);
    before.add([new File(['x'], 'agenda.pdf')]);
    await Promise.resolve();
    before.stop();
    const after = dmDraft(api, 12, '', memory);
    const send = vi.fn(() => true);
    render(<DmComposer name="Grace" draft={after} onSend={send} />);
    const button = screen.getByRole<HTMLButtonElement>('button', { name: 'Send' });
    expect(button.disabled).toBe(true);
    fireEvent.keyDown(await ready(), { key: 'Enter' });
    expect(send).not.toHaveBeenCalled();

    await act(async () => { metadata.resolve(uploaded('agenda.pdf')); await metadata.promise; });
    expect(button.disabled).toBe(false);
    fireEvent.click(button);
    expect(send).toHaveBeenCalledExactlyOnceWith('', [uploaded('agenda.pdf').value]);
  });

  it.each(['network', 'rate_limited', 'not_sent'] as const)('asks for the file name again after %s', async (failure) => {
    const fileMeta = vi.fn<DmApi['fileMeta']>().mockResolvedValueOnce({ ok: false, failure }).mockResolvedValue(uploaded('agenda.pdf'));
    const { api } = fake({ uploadFile: vi.fn<DmApi['uploadFile']>().mockResolvedValue(uploaded('agenda.pdf')), fileMeta });
    const before = dmDraft(api, 12, '', memory);
    before.add([new File(['x'], 'agenda.pdf')]);
    await Promise.resolve();
    before.stop();
    vi.useFakeTimers();
    try {
      const after = dmDraft(api, 12, '', memory);
      after.resolveFiles();
      await vi.advanceTimersByTimeAsync(4_999);
      expect(after.get().files).toMatchObject([{ uploaded: { id: 41 } }]);
      expect(fileMeta).toHaveBeenCalledTimes(1);
      await vi.advanceTimersByTimeAsync(1);
      expect(after.get().files).toMatchObject([{ uploaded: { id: 41, filename: 'agenda.pdf' } }]);
      after.stop();
    } finally {
      vi.useRealTimers();
    }
  });

  it('can send a files-only draft whose file name cannot be read after a reload', async () => {
    const { api } = fake({
      uploadFile: vi.fn<DmApi['uploadFile']>().mockResolvedValue(uploaded('agenda.pdf')),
      fileMeta: vi.fn<DmApi['fileMeta']>().mockResolvedValue({ ok: false, failure: 'not_found' }),
    });
    const before = dmDraft(api, 12, '', memory);
    before.add([new File(['x'], 'agenda.pdf')]);
    await Promise.resolve();
    before.stop();
    const send = vi.fn(() => true);
    render(<DmComposer name="Grace" draft={dmDraft(api, 12, '', memory)} onSend={send} />);
    const button = screen.getByRole<HTMLButtonElement>('button', { name: 'Send' });
    expect(button.disabled).toBe(true);
    await waitFor(() => { expect(button.disabled).toBe(false); });
    fireEvent.click(button);
    expect(send).toHaveBeenCalledExactlyOnceWith('', [{ id: 41, filename: 'Attachment' }]);
  });

  it.each(['unauthorized', 'not_found', 'forbidden', 'own_sign_in_required'] as const)(
    'only forgets the conversation on a transcript %s if it confirms lost access',
    async (failure) => {
      const get = vi.fn<DmApi['get']>().mockResolvedValue({ ok: false, failure });
      const { api } = fake({ get });
      const draft = dmDraft(api, 12, '', memory);
      draft.setText(draftText);
      const sends = pendingSends(memory);
      sends.update(() => [{ nonce: 'one', at: new Date().toISOString(), body: 'Text', draftText: 'Text', files: [], status: 'unconfirmed' }]);
      const before = loadDmStored(me, scope);
      const blocked = new Set<number>();
      const { result } = renderHook(() =>
        useDmTranscript(api, scope, 12, true, true, blocked, undefined, sends, 0, null, undefined, draft));
      await waitFor(() => { expect(result.current.state.status).toBe(failure === 'own_sign_in_required' ? failure : 'gone'); });
      expect(result.current.canWrite).toBe(false);
      const retained = failure === 'unauthorized' || failure === 'forbidden';
      expect(draft.get().text).toBe(retained ? draftText : '');
      expect(sends.get()).toHaveLength(retained ? 1 : 0);
      expect(loadDmStored(me, scope)).toEqual(retained ? before : undefined);
    },
  );

  it('keeps working drafts and sends in memory when the browser refuses storage', () => {
    for (const method of ['getItem', 'setItem', 'removeItem'] as const) {
      vi.spyOn(Storage.prototype, method).mockImplementation(() => { throw new Error('storage denied'); });
    }
    const draft = dmDraft(null, 12, '', memory);
    draft.setText(draftText);
    expect(draft.get().text).toBe(draftText);
    const sends = pendingSends(memory);
    sends.update(() => [{ nonce: 'one', at: new Date().toISOString(), body: 'Text', draftText: 'Text', files: [], status: 'sending' }]);
    expect(sends.get()).toHaveLength(1);
    expect(pendingSends(memory).get()).toHaveLength(0);
  });
});

// Issue #3943: what the server says of an upload it dropped is what it says of
// one that a message stored more than a day ago has.
describe('a direct message whose uploads the server refuses (issue #3943)', () => {
  const memory = { principal: me, scope, conversation: 12 };
  const refusal = { ok: false, failure: 'file_not_attachable' } as const;
  const gone = { ok: false, failure: 'not_found' } as const;
  const text = 'These are my notes.';
  const at = '2026-12-20T09:00:00.000Z';
  const stored = (nonce: string) => ({ ...ownMessage(), id: 4400, body: text, client_nonce: nonce });
  const log = () => within(screen.getByRole('log', { name: 'Messages' }));
  const pendingRow = () => within(log().getByText(text).closest('li') as HTMLLIElement);

  // A server whose uploads get the ids from 41 on, and that has dropped the
  // ones named in expired.
  function server(expired: Set<number>) {
    const names = new Map<number, string>();
    let next = 41;
    const uploadFile = vi.fn<DmApi['uploadFile']>((_conversation, name) => {
      names.set(next, name);
      return Promise.resolve(uploaded(name, next++));
    });
    const fileMeta = vi.fn<DmApi['fileMeta']>((_conversation, id) =>
      Promise.resolve(expired.has(id) ? gone : uploaded(names.get(id) ?? '', id)));
    const send = vi.fn<DmApi['send']>((_conversation, request) => Promise.resolve(
      request.file_ids?.some((id) => expired.has(id)) === true ? refusal
        : { ok: true, message: { ...stored(request.client_nonce), file_ids: request.file_ids } }));
    return { uploadFile, fileMeta, send };
  }

  async function write(...names: string[]) {
    const box = await ready();
    fireEvent.change(box, { target: { value: text } });
    pick(...names);
    await screen.findByRole('button', { name: `Remove ${names.at(-1) ?? ''}` });
    return box;
  }

  it('Retry on the waiting message uploads only the file that is gone and sends with the same nonce', async () => {
    const api = server(new Set([41]));
    const answer = later<Awaited<ReturnType<DmApi['send']>>>();
    api.send.mockReturnValueOnce(answer.promise);
    const f = fake(api);
    render(routes(f.api, 12));
    const box = await write('notes.txt', 'plan.txt');
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    fireEvent.change(box, { target: { value: 'Newer draft' } });
    await act(async () => { answer.resolve(refusal); await answer.promise; });
    await waitFor(() => { expect(pendingRow().getByRole('alert').textContent).toBe('Not sent: notes.txt is no longer on the server. Retry uploads it again.'); });
    fireEvent.click(pendingRow().getByRole('button', { name: 'Retry' }));
    await waitFor(() => { expect(api.send).toHaveBeenCalledTimes(2); });
    expect(api.uploadFile.mock.calls.map(([, name]) => name)).toEqual(['notes.txt', 'plan.txt', 'notes.txt']);
    const [first, second] = api.send.mock.calls.map(([, request]) => request);
    expect(second).toEqual({ ...first, file_ids: [43, 42] });
    await waitFor(() => { expect(log().queryByRole('alert')).toBeNull(); });
    expect(box.value).toBe('Newer draft');
  });

  it('keeps the message and its files when the new upload fails, and says why', async () => {
    const api = server(new Set([41]));
    const answer = later<Awaited<ReturnType<DmApi['send']>>>();
    api.send.mockReturnValueOnce(answer.promise);
    render(routes(fake(api).api, 12));
    const box = await write('notes.txt');
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    fireEvent.change(box, { target: { value: 'Newer draft' } });
    await act(async () => { answer.resolve(refusal); await answer.promise; });
    api.uploadFile.mockResolvedValueOnce({ ok: false, failure: 'network' });
    fireEvent.click(await pendingRow().findByRole('button', { name: 'Retry' }));
    await waitFor(() => { expect(pendingRow().getByRole('alert').textContent).toBe('Not sent: notes.txt: Upload failed. Try again.'); });
    expect(api.send).toHaveBeenCalledTimes(1);
    fireEvent.click(pendingRow().getByRole('button', { name: 'Retry' }));
    await waitFor(() => { expect(api.send).toHaveBeenCalledTimes(2); });
    expect(api.send.mock.calls[1]?.[1].file_ids).toEqual([42]);
  });

  it('gives an empty composer its text and files back, and Retry there uploads the one that is gone', async () => {
    const api = server(new Set([41]));
    render(routes(fake(api).api, 12));
    const box = await write('notes.txt', 'plan.txt');
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    expect((await screen.findByRole('alert')).textContent).toBe('notes.txt is no longer on the server. Retry uploads it again.');
    expect(box.value).toBe(text);
    const send = screen.getByRole<HTMLButtonElement>('button', { name: 'Send' });
    expect(send.disabled).toBe(true);
    fireEvent.click(screen.getByRole('button', { name: 'Retry upload of notes.txt' }));
    await waitFor(() => { expect(send.disabled).toBe(false); });
    fireEvent.click(send);
    await waitFor(() => { expect(api.send).toHaveBeenCalledTimes(2); });
    expect(api.send.mock.calls[1]?.[1]).toMatchObject({ body: text, file_ids: [43, 42] });
  });

  // The first answer was lost and the nonce is too old for the server to know.
  const restored = [{ nonce: 'old', at, body: text, draftText: text, files: [{ id: 41 }], status: 'unconfirmed' as const, after: 4290 }];
  type Pages = Awaited<ReturnType<DmApi['history']>>;
  const page = (messages: ReturnType<typeof stored>[], next?: number): Pages =>
    ({ ok: true, value: { order: 'asc', messages, ...(next === undefined ? {} : { next_after: next }) } });
  it.each<[string, Record<number, Pages>, string | null, string]>([
    ['it is found on a later page', { 4290: page([stored('another')], 4350), 4350: page([stored('old')]) }, null, 'settled'],
    ['the reading fails on the way', { 4290: page([stored('another')], 4350), 4350: { ok: false, failure: 'network' } }, 'Not confirmed. It may not have been sent.', 'unconfirmed'],
    ['the reading does not move on', { 4290: page([stored('another')], 4290) }, 'Not confirmed. It may not have been sent.', 'unconfirmed'],
    ['it is not in the conversation', { 4290: page([stored('another')]) }, 'Not sent: notes.txt is no longer on the server. Choose it again.', 'failed'],
  ])('reads the conversation before it says that an older send failed: %s', async (_when, pages, line, status) => {
    const expired = new Set<number>();
    const api = server(expired);
    api.fileMeta.mockImplementation(() => Promise.resolve(expired.has(41) ? gone : uploaded('notes.txt')));
    const history = vi.fn<DmApi['history']>((_conversation, query) =>
      Promise.resolve(query.order === 'desc' ? { ok: true, value: { order: 'desc', messages: [] } } : pages[query.after ?? 0] as Pages));
    const f = fake({ ...api, history });
    const sends = pendingSends(memory);
    sends.update(() => restored);
    // As the page of a reload finds it: names and files are not stored.
    const back = pendingSends(memory);
    const draft = dmDraft(f.api, 12);
    const blocked = new Set<number>();
    const view = renderHook(() => useDmTranscript(f.api, scope, 12, true, true, blocked, undefined, back, 0, null, undefined, draft));
    await waitFor(() => { expect(view.result.current.canWrite).toBe(true); });
    await waitFor(() => { expect(back.get()[0]?.files[0]?.filename).toBe('notes.txt'); });
    expect(window.sessionStorage.getItem('conch.web.drafts')).not.toContain('notes.txt');
    expired.add(41);
    await act(async () => { await view.result.current.retry('old'); });
    expect(api.send).toHaveBeenCalledTimes(1);
    expect(api.uploadFile).not.toHaveBeenCalled();
    expect(back.get().map((send) => send.status)).toEqual(status === 'settled' ? [] : [status]);
    view.unmount();
    // What the person reads, after one more reload.
    const shown = pendingSends(memory);
    shown.update((held) => held.map((send) => ({ ...send, files: [{ id: 41, filename: 'notes.txt' }] })));
    render(<DmTranscript conversationId={12} api={f.api} scope={scope} viewer={me} draft="" onDraft={vi.fn()} pendingSends={shown} />);
    await ready();
    if (line === null) expect(screen.queryByText(text)).toBeNull();
    else {
      expect(pendingRow().getByRole('alert').textContent).toBe(line);
      expect(pendingRow().queryByRole('button', { name: 'Retry' }) === null).toBe(status === 'failed');
    }
  });

  it.each([
    ['the server has no such file', gone, [0]],
    ['the id went to another upload of theirs', uploaded('newer.txt'), [0]],
    ['the id went to an upload of the peer', { ok: true as const, value: { ...uploaded('notes.txt').value, uploader_id: 5 } }, [0]],
    ['the server still has it', uploaded('notes.txt'), []],
    ['the server does not answer', { ok: false as const, failure: 'network' as const }, []],
  ] as const)('tells which file is gone when %s', async (_when, answer, lost) => {
    const { api } = fake({ fileMeta: vi.fn<DmApi['fileMeta']>().mockResolvedValue(answer) });
    expect(await goneFiles(api, 12, 5, [uploaded('notes.txt').value])).toEqual(lost);
  });

  // Issue #3951: the server gives the id of an expired upload to the next one.
  const twoGone = (files: readonly { readonly id: number; readonly filename?: string; readonly chosen?: File }[]) => [{
    nonce: 'two', at, body: text, draftText: text, files, status: 'failed' as const, failure: 'file_not_attachable' as const, lost: [0, 1],
  }];
  const chosenFile = (name: string) => new File(['x'], name);
  const open = async (api: DmApi, sends: ReturnType<typeof pendingSends>) => {
    const draft = dmDraft(api, 12);
    const blocked = new Set<number>();
    const view = renderHook(() => useDmTranscript(api, scope, 12, true, true, blocked, undefined, sends, 0, null, undefined, draft));
    await waitFor(() => { expect(view.result.current.canWrite).toBe(true); });
    return view;
  };

  it('keeps the text through a reload when a new upload got the id of a file that is gone, and never takes one for the other', async () => {
    const files = [{ id: 41, filename: 'notes.txt', chosen: chosenFile('notes.txt') }, { id: 42, filename: 'plan.txt', chosen: chosenFile('plan.txt') }];
    const second = later<Awaited<ReturnType<DmApi['uploadFile']>>>();
    const uploadFile = vi.fn<DmApi['uploadFile']>()
      .mockResolvedValueOnce(uploaded('notes.txt', 42))
      .mockReturnValueOnce(second.promise)
      .mockResolvedValueOnce(uploaded('plan.txt', 43));
    const send = vi.fn<DmApi['send']>().mockResolvedValue({ ok: true, message: stored('two') });
    const fileMeta = vi.fn<DmApi['fileMeta']>().mockResolvedValue(uploaded('notes.txt', 42));
    const { api } = fake({ uploadFile, send, fileMeta });
    const sends = pendingSends(memory);
    sends.update(() => twoGone(files));
    const view = await open(api, sends);
    const reloaded = () => pendingSends(memory).get().map(({ body, status, failure, lost }) => ({ body, status, failure, lost }));
    const kept = [{ body: text, status: 'failed', failure: 'file_not_attachable', lost: [1] }];

    let retried = Promise.resolve();
    act(() => { retried = view.result.current.retry('two'); });
    await waitFor(() => { expect(uploadFile).toHaveBeenCalledTimes(2); });
    // A reload now, while the second file is on its way, and after it failed.
    expect(reloaded()).toEqual(kept);
    await act(async () => { second.resolve({ ok: false, failure: 'network' }); await retried; });
    expect(reloaded()).toEqual(kept);
    // The name of the new upload is not given to the file that is gone.
    const back = pendingSends(memory);
    const after = await open(api, back);
    await waitFor(() => { expect(back.get()[0]?.files[0]?.filename).toBe('notes.txt'); });
    expect(back.get()[0]?.files[1]?.filename).toBeUndefined();
    after.unmount();

    await act(async () => { await view.result.current.retry('two'); });
    expect(uploadFile.mock.calls.map(([, name]) => name)).toEqual(['notes.txt', 'plan.txt', 'plan.txt']);
    expect(send.mock.calls.map(([, request]) => request.file_ids)).toEqual([[42, 43]]);
  });

  it('keeps the new upload of a composer that also shows a file with its id that is gone', async () => {
    const { api } = fake({ uploadFile: vi.fn<DmApi['uploadFile']>().mockResolvedValue(uploaded('plan.txt', 42)), fileMeta: vi.fn<DmApi['fileMeta']>().mockResolvedValue(gone) });
    const draft = dmDraft(api, 12, '', memory);
    expect(draft.restoreRefused(text, [{ id: 42 }], [0])).toBe(true);
    draft.add([chosenFile('plan.txt')]);
    await waitFor(() => { expect(draft.get().files.at(-1)?.status).toBe('ready'); });
    const back = dmDraft(api, 12, '', memory).get();
    expect(back.text).toBe(text);
    expect(back.files.map((item) => 'uploaded' in item ? item.uploaded.id : null)).toEqual([42]);
  });

  it('asks for the file again when it cannot be read any more', async () => {
    const chosen = chosenFile('notes.txt');
    chosen.slice = () => ({ arrayBuffer: () => Promise.reject(new DOMException('changed', 'NotReadableError')) }) as unknown as Blob;
    const { api } = fake({ uploadFile: vi.fn<DmApi['uploadFile']>().mockResolvedValue({ ok: false, failure: 'network' }) });
    const sends = pendingSends();
    sends.update(() => twoGone([{ id: 41, filename: 'notes.txt', chosen }]));
    render(<DmTranscript conversationId={12} api={api} scope={scope} viewer={me} draft="" onDraft={vi.fn()} pendingSends={sends} />);
    await ready();
    fireEvent.click(pendingRow().getByRole('button', { name: 'Retry' }));
    await waitFor(() => { expect(pendingRow().getByRole('alert').textContent).toBe('Not sent: notes.txt can’t be read any more. It may have been changed or deleted. Choose it again.'); });
    expect(pendingRow().queryByRole('button', { name: 'Retry' })).toBeNull();
  });

  it('does not promise a Retry that is not there when the person cannot write', async () => {
    const f = fake();
    const sends = pendingSends();
    sends.update(() => twoGone([{ id: 41, filename: 'notes.txt', chosen: chosenFile('notes.txt') }]));
    const view = (enabled: boolean) => <DmTranscript conversationId={12} api={f.api} scope={scope} viewer={me} draft="" onDraft={vi.fn()} pendingSends={sends} enabled={enabled} />;
    const { rerender } = render(view(true));
    await ready();
    expect(pendingRow().getByRole('alert').textContent).toBe('Not sent: notes.txt is no longer on the server. Retry uploads it again.');
    expect(pendingRow().getByRole('button', { name: 'Retry' })).toBeDefined();
    rerender(view(false));
    expect(pendingRow().getByRole('alert').textContent).toBe('Not sent: notes.txt is no longer on the server.');
    expect(pendingRow().queryByRole('button', { name: 'Retry' })).toBeNull();
  });
});
