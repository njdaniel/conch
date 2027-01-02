import { useEffect, useMemo } from 'react';
import { act, cleanup, renderHook, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { keptAcross, type AuthNotice } from '../state/auth';
import { clearStored, loadDmStored, saveDmStored } from '../state/draftStore';
import type { DmApi } from './api';
import { scopeKey } from './keys';
import { useDmDraftOwners, type DmDraftHandoff } from './sessionDrafts';
import { fake, file, later, me, ownMessage } from './testkit';
import { useDmTranscript } from './useDmTranscript';

const origin = 'https://a.example';
const scope = scopeKey(origin, me);
const conversation = 12;
const draftText = 'A thought half written.';
const noBlocks = new Set<number>();
const tabStore = () => sessionStorage.getItem('conch.web.drafts');

interface SignIn {
  readonly api: DmApi | null;
  readonly account: number;
  readonly server: string;
  readonly notice: AuthNotice | null;
}

function page(api: DmApi) {
  const kept: DmDraftHandoff['kept'] = { current: { dms: null } };
  const initialProps: SignIn = { api, account: me, server: origin, notice: null };
  const mounted = renderHook(({ api, account, server, notice }: SignIn) => {
    const scope = scopeKey(server, account);
    const memory = useMemo(() => account === 0 ? undefined : { scope, principal: account }, [scope, account]);
    const owners = useDmDraftOwners(api, memory, scope, account, false, { kept, keepEnded: account === 0 ? keptAcross(notice) : undefined });
    useEffect(() => {
      if (account === 0 && notice !== 'network') clearStored();
    }, [account, notice]);
    return owners;
  }, { initialProps });
  return {
    ...mounted,
    kept,
    end: (notice: AuthNotice | null) => { mounted.rerender({ api: null, account: 0, server: origin, notice }); },
    signIn: (api: DmApi, account = me, server = origin) => { mounted.rerender({ api, account, server, notice: null }); },
  };
}

async function open(api: DmApi, owners: ReturnType<typeof useDmDraftOwners>) {
  const draft = owners.drafts.forConversation(conversation);
  const sends = owners.sendsFor(conversation);
  const view = renderHook(() => useDmTranscript(api, scope, conversation, true, true, noBlocks, undefined, sends, 0, null, undefined, draft));
  await waitFor(() => { expect(view.result.current.canWrite).toBe(true); });
  return { ...view, draft, sends };
}

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  clearStored();
});

describe('DM drafts across a sign-in', () => {
  it('restores the same person’s draft, open edit, attachments and sends without posting', async () => {
    const arrived = later<Awaited<ReturnType<DmApi['send']>>>();
    const missing = later<Awaited<ReturnType<DmApi['send']>>>();
    const firstSend = vi.fn<DmApi['send']>().mockReturnValueOnce(arrived.promise).mockReturnValueOnce(missing.promise);
    const lateUpload = later<Awaited<ReturnType<DmApi['uploadFile']>>>();
    const uploaded = file();
    const firstUpload = vi.fn<DmApi['uploadFile']>().mockResolvedValueOnce({ ok: true, value: uploaded }).mockReturnValueOnce(lateUpload.promise);
    const beforeApi = fake({ send: firstSend, uploadFile: firstUpload }).api;
    const tab = page(beforeApi);
    const before = await open(beforeApi, tab.result.current);
    const picked = new File(['first'], 'first.txt');
    const uploading = new File(['second'], 'second.txt');
    const edit = { id: 52, text: 'Edited text', original: 'Edit base', lastSent: 'Edited text', saving: true, failure: null };
    vi.useFakeTimers();
    await act(async () => {
      expect(before.result.current.send('Delivered before sign-out.', [])).toBe(true);
      expect(before.result.current.send('', [uploaded])).toBe(true);
      before.draft.setText(draftText);
      before.draft.add([picked, uploading]);
      before.draft.setEdit(null, edit);
      await Promise.resolve();
    });
    // Both requests have left by the time the sign-in ends.
    await act(async () => { await vi.advanceTimersByTimeAsync(3000); });
    vi.useRealTimers();
    saveDmStored(me, scope, 14, { draft: { text: 'Another conversation', fileIds: [] } });
    const [sent, waiting] = firstSend.mock.calls.map(([, request]) => request);
    if (sent === undefined || waiting === undefined) throw new Error('Missing pending requests');
    const delivered = { ...ownMessage(), body: sent.body, client_nonce: sent.client_nonce };
    before.unmount();
    tab.end('expired');
    expect(tabStore()).toBeNull();
    expect(firstUpload.mock.calls[1]?.[4].aborted).toBe(true);
    expect(before.draft.get().text).toBe('');

    const completed = { ...uploaded, id: uploaded.id + 1, filename: uploading.name };
    const secondUpload = vi.fn<DmApi['uploadFile']>().mockResolvedValue({ ok: true, value: completed });
    const retry = vi.fn<DmApi['send']>().mockResolvedValue({ ok: true, message: { ...delivered, id: delivered.id + 1, body: waiting.body, client_nonce: waiting.client_nonce } });
    const history = vi.fn<DmApi['history']>().mockResolvedValue({ ok: true, value: { order: 'desc', messages: [delivered] } });
    const afterApi = fake({ send: retry, history, uploadFile: secondUpload }).api;
    tab.signIn(afterApi);
    const after = await open(afterApi, tab.result.current);
    expect(tab.kept.current.dms).toBeNull();
    expect(after.draft).not.toBe(before.draft);
    expect(after.draft.getEdit()).toEqual({ ...edit, saving: false, lastSent: null });
    expect(after.draft.get()).toMatchObject({ text: draftText, files: [{ status: 'ready', uploaded }, { status: 'pending', chosen: uploading }] });
    expect(loadDmStored(me, scope)?.drafts['12']).toMatchObject({ text: draftText, fileIds: [uploaded.id] });
    expect(tab.result.current.drafts.forConversation(14).get().text).toBe('Another conversation');
    expect(after.result.current.messages).toContainEqual(delivered);
    expect(after.sends.get()).toMatchObject([{ nonce: waiting.client_nonce, status: 'unconfirmed' }]);
    expect(retry).not.toHaveBeenCalled();
    expect(secondUpload).not.toHaveBeenCalled();

    const stored = tabStore();
    await act(async () => {
      arrived.resolve({ ok: true, message: delivered });
      missing.resolve({ ok: false, failure: 'file_not_attachable' });
      lateUpload.resolve({ ok: true, value: { ...completed, id: completed.id + 1 } });
      await Promise.all([arrived.promise, missing.promise, lateUpload.promise]);
    });
    expect(tabStore()).toBe(stored);
    const pendingFile = after.draft.get().files[1];
    if (pendingFile === undefined) throw new Error('Missing interrupted upload');
    await act(async () => {
      after.draft.retry(pendingFile.key);
      await Promise.resolve();
    });
    expect(secondUpload.mock.calls[0]?.[3]).toBe(uploading);
    expect(loadDmStored(me, scope)?.drafts['12']?.fileIds).toEqual([uploaded.id, completed.id]);
    await act(async () => { await after.result.current.retry(waiting.client_nonce); });
    expect(retry).toHaveBeenCalledExactlyOnceWith(conversation, waiting);
    expect(after.sends.get()).toEqual([]);
  });

  it.each(['reload', 'sign-in ended'] as const)('keeps a waiting send for explicit Retry after %s', async (event) => {
    const first = later<Awaited<ReturnType<DmApi['send']>>>();
    const send = vi.fn<DmApi['send']>().mockReturnValue(first.promise);
    const beforeApi = fake({ send }).api;
    const tab = page(beforeApi);
    const before = await open(beforeApi, tab.result.current);
    act(() => {
      expect(before.result.current.send('Already posting', [])).toBe(true);
      expect(before.result.current.send('Still waiting', [])).toBe(true);
    });
    const waiting = before.sends.get()[1];
    if (waiting === undefined) throw new Error('Missing waiting send');
    expect(loadDmStored(me, scope)?.pending['12']?.[1]).toMatchObject({ nonce: waiting.nonce, outcome: 'failed', failure: 'not_sent' });

    before.unmount();
    const retry = vi.fn<DmApi['send']>().mockResolvedValue({ ok: true, message: ownMessage() });
    const afterApi = fake({ send: retry }).api;
    if (event === 'reload') tab.unmount();
    else {
      tab.end('expired');
      tab.signIn(afterApi);
    }
    const after = await open(afterApi, event === 'reload' ? page(afterApi).result.current : tab.result.current);
    await act(async () => { first.resolve({ ok: true, message: ownMessage() }); await first.promise; });
    expect(send).toHaveBeenCalledTimes(1);
    expect(retry).not.toHaveBeenCalled();
    expect(after.sends.get()).toContainEqual(expect.objectContaining({ nonce: waiting.nonce, status: 'failed', failure: 'not_sent' }));
    await act(async () => { await after.result.current.retry(waiting.nonce); });
    expect(retry).toHaveBeenCalledExactlyOnceWith(conversation, { body: 'Still waiting', client_nonce: waiting.nonce });
  });

  it.each(['another person', 'another server', 'Sign out'] as const)('drops the draft after %s, even when an old send answers late', async (choice) => {
    const replying = later<Awaited<ReturnType<DmApi['send']>>>();
    const send = vi.fn<DmApi['send']>().mockReturnValue(replying.promise);
    const firstApi = fake({ send }).api;
    const tab = page(firstApi);
    const before = await open(firstApi, tab.result.current);
    act(() => {
      expect(before.result.current.send('A private send.', [file()])).toBe(true);
      before.draft.setText(draftText);
    });
    before.unmount();
    tab.end(choice === 'Sign out' ? null : 'expired');
    expect(tabStore()).toBeNull();
    if (choice === 'Sign out') expect(tab.kept.current.dms).toBeNull();

    const nextApi = fake().api;
    tab.signIn(nextApi, choice === 'another person' ? me + 1 : me, choice === 'another server' ? 'https://b.example' : origin);
    expect(tab.kept.current.dms).toBeNull();
    expect(tab.result.current.drafts.forConversation(conversation).get().text).toBe('');
    expect(tab.result.current.sendsFor(conversation).get()).toEqual([]);
    await act(async () => {
      replying.resolve({ ok: false, failure: 'file_not_attachable' });
      await replying.promise;
    });
    expect(tabStore()).toBeNull();

    tab.end(null);
    tab.signIn(firstApi);
    expect(tab.result.current.drafts.forConversation(conversation).get().text).toBe('');
    expect(tab.result.current.sendsFor(conversation).get()).toEqual([]);
    expect(tabStore()).toBeNull();
  });

  it('keeps the text typed after signing back in when the older draft is given back', () => {
    const api = fake().api;
    const tab = page(api);
    tab.result.current.drafts.forConversation(conversation).setText(draftText);
    tab.end('expired');
    const kept = tab.kept.current.dms;
    if (kept === null) throw new Error('Missing draft handoff');
    tab.signIn(api);
    const draft = tab.result.current.drafts.forConversation(conversation);
    draft.setText('New words');
    tab.result.current.restore(kept);
    expect(draft.get().text).toBe('New words');
    expect(loadDmStored(me, scope)?.drafts['12']?.text).toBe('New words');
  });
});
