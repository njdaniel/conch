import { afterEach, describe, expect, it, vi } from 'vitest';
import { capped, clearStored, draftBudgetBytes, forgetChannelStored, loadDmStored, loadStored, maxStoredPending, pendingBudgetBytes, pruneDmStored, pruneStored, saveDmStored, saveDrafts, saveEdit, savePending, saveReplies, type StoredDmPending } from './draftStore';
import type { PendingSend } from './messages';

const pending = (body: string, extra: Partial<PendingSend> = {}): PendingSend => ({
  localId: 1,
  channelId: 7,
  authorId: 2,
  body,
  at: 10,
  status: 'sending',
  phase: 'posting',
  attachments: [],
  reconcileAfter: 4,
  requestId: 'browser-send-1',
  ...extra,
});

afterEach(() => {
  vi.restoreAllMocks();
  window.sessionStorage.clear();
});

describe('the pending sends kept across a reload (issue #3813)', () => {
  it('restores an interrupted send as unconfirmed and a refused one as failed, with its audience and reply root', () => {
    savePending(2, {
      7: [pending('maybe')],
      8: [pending('no', { localId: 3, channelId: 8, status: 'failed', phase: 'failed', audience: { kind: 'principals', principal_ids: [4, 3] }, threadRootId: 12 })],
    });
    saveDrafts(2, { 7: 'still typing' });
    expect(loadStored(2).pending).toEqual({
      '7': [{ localId: 1, channelId: 7, authorId: 2, body: 'maybe', at: 10, outcome: 'unconfirmed', reconcileAfter: 4, requestId: 'browser-send-1' }],
      '8': [{ localId: 3, channelId: 8, authorId: 2, body: 'no', at: 10, outcome: 'failed', audience: { kind: 'principals', principal_ids: [4, 3] }, threadRootId: 12, reconcileAfter: 4, requestId: 'browser-send-1' }],
    });
    expect(loadStored(3).pending).toEqual({});
  });

  it('keeps text and uploaded file ids, never local file bytes or names', () => {
    const attachment = {
      clientId: 1,
      filename: 'private-name.png',
      mediaType: 'image/png',
      size: 12,
      bytes: new Blob(['secret-bytes']),
      spoiler: false,
      status: 'ready',
      attempt: 1,
      fileId: 90,
    } as const;
    savePending(2, { 7: [pending('caption', { attachments: [attachment], payload: { schema: 'conch.file_attachment.v1', data: { file_ids: [90] } } })] });
    expect(loadStored(2).pending['7']?.[0]).toMatchObject({ body: 'caption', payload: { schema: 'conch.file_attachment.v1', data: { file_ids: [90] } } });
    expect(window.sessionStorage.getItem('conch.web.drafts')).not.toContain('private-name.png');
    expect(window.sessionStorage.getItem('conch.web.drafts')).not.toContain('secret-bytes');
  });

  it('keeps which uploads are lost, and only those the send has (issue #3943)', () => {
    savePending(2, { 7: [pending('caption', { lost: [90, 4], payload: { schema: 'conch.file_attachment.v1', data: { file_ids: [90, 91] } } })] });
    expect(loadStored(2).pending['7']?.[0]?.lost).toEqual([90]);
    saveDmStored(2, 'scope', 7, { pending: [{ nonce: 'n', at: new Date(0).toISOString(), body: 'caption', fileIds: [51, 52], outcome: 'failed', failure: 'file_not_attachable', after: 40, lost: [1, 9] }] });
    expect(loadDmStored(2, 'scope')?.pending['7']?.[0]).toMatchObject({ after: 40, lost: [1] });
  });

  it('keeps a direct message whose new upload got the id of a file that is gone, which is the later one (issue #3943)', () => {
    saveDmStored(2, 'scope', 7, { pending: [{ nonce: 'n', at: new Date(0).toISOString(), body: 'caption', fileIds: [42, 42], outcome: 'failed', failure: 'file_not_attachable' }] });
    expect(loadDmStored(2, 'scope')?.pending['7']?.[0]).toMatchObject({ body: 'caption', fileIds: [42, 42], lost: [1] });
  });

  it('keeps only the newest lines up to the count limit', () => {
    const sends = Array.from({ length: maxStoredPending + 1 }, (_, index) => pending(`line ${String(index)}`, { localId: index + 1, at: index }));
    savePending(2, { 7: sends });
    const kept = loadStored(2).pending['7'] ?? [];
    expect(kept).toHaveLength(maxStoredPending);
    expect(kept[0]?.body).toBe('line 1');
    expect(kept.at(-1)?.body).toBe(`line ${String(maxStoredPending)}`);
  });

  it('keeps only whole lines within the per-line and total text byte budgets', () => {
    savePending(2, { 7: [pending('a'.repeat(pendingBudgetBytes))] });
    expect(loadStored(2).pending).toEqual({});
    savePending(2, { 7: [pending('a'.repeat(pendingBudgetBytes - 2)), pending('new', { localId: 2, at: 11 })] });
    expect(loadStored(2).pending['7']?.map((send) => send.body)).toEqual(['new']);
  });

  it('drops foreign or malformed lines instead of widening their audience or changing their channel', () => {
    const good = { localId: 1, channelId: 7, authorId: 2, body: 'kept', at: 10, outcome: 'unconfirmed', attachments: [], reconcileAfter: 4, requestId: 'browser-send-1' };
    window.sessionStorage.setItem('conch.web.drafts', JSON.stringify({
      principal: 2,
      pending: {
        7: [good, { ...good, localId: 2, authorId: 3 }, { ...good, localId: 3, audience: { kind: 'principals', principal_ids: [3, '4'] } }, { ...good, localId: 4, payload: { schema: 'unknown', data: {} } }],
        8: [{ ...good, localId: 5 }],
      },
    }));
    expect(loadStored(2).pending['7']?.map((send) => send.localId)).toEqual([1]);
    expect(loadStored(2).pending['8']).toBeUndefined();
  });
});

describe('the drafts kept across a reload', () => {
  it('saves by channel id and restores for the same person', () => {
    saveDrafts(2, { 7: 'half a thou', 8: 'other' });
    expect(loadStored(2).drafts).toEqual({ '7': 'half a thou', '8': 'other' });
  });

  it('drops a draft that is emptied (sent), and everything once none is left', () => {
    saveDrafts(2, { 7: 'x', 8: 'y' });
    saveDrafts(2, { 8: 'y' });
    expect(loadStored(2).drafts).toEqual({ '8': 'y' });
    saveDrafts(2, {});
    expect(window.sessionStorage.length).toBe(0);
  });

  it('is gone at sign-out', () => {
    saveDrafts(2, { 7: 'secret thought' });
    saveEdit(2, 7, { message: 1, text: 'edit' });
    clearStored();
    expect(window.sessionStorage.length).toBe(0);
  });

  it('is given to nobody else, and removed when another person signs in', () => {
    saveDrafts(2, { 7: 'first person’s' });
    expect(loadStored(3)).toEqual({ principal: 3, drafts: {}, targets: {}, edits: {}, replies: {}, pending: {} });
    expect(window.sessionStorage.length).toBe(0);
  });

  it('is under the channel id, so a rename keeps it, and a lost channel forgets it', () => {
    saveDrafts(2, { 7: 'x', 8: 'y' });
    saveEdit(2, 7, { message: 4, text: 'e' });
    expect(loadStored(2).drafts['7']).toBe('x');
    forgetChannelStored(2, 7);
    expect(loadStored(2)).toMatchObject({ drafts: { '8': 'y' }, edits: {} });
  });

  it('keeps an open edit by message id beside the drafts', () => {
    saveEdit(2, 7, { message: 4, text: 'e' });
    saveDrafts(2, { 7: 'x' });
    expect(loadStored(2)).toMatchObject({ drafts: { '7': 'x' }, edits: { '7': { message: 4, text: 'e' } } });
    saveEdit(2, 7, null);
    expect(loadStored(2).edits).toEqual({});
  });

  it('keeps each draft to what a post request can carry beside its envelope', () => {
    const jsonBytes = (text: string) => new TextEncoder().encode(JSON.stringify(text)).length;
    // Plain text: JSON adds the two quotes.
    const exact = 'a'.repeat(draftBudgetBytes - 2);
    expect(capped(exact)).toBe(exact);
    expect(capped(`${exact}a`)).toBe(exact);
    expect(capped('short')).toBe('short');
    // Escaping grows the text: quotes cost two bytes each.
    const quotes = '"'.repeat(draftBudgetBytes);
    expect(jsonBytes(capped(quotes))).toBeLessThanOrEqual(draftBudgetBytes);
    expect(capped(quotes).length).toBeGreaterThan(draftBudgetBytes / 2 - 3);
    // Multi-byte text is measured in bytes.
    expect(jsonBytes(capped('é'.repeat(draftBudgetBytes)))).toBeLessThanOrEqual(draftBudgetBytes);
  });

  it('never cuts an emoji in two', () => {
    const emoji = '😀';
    // Room for the quotes and one byte short of the last emoji.
    const fill = 'a'.repeat(draftBudgetBytes - 2 - 4 + 1);
    const cut = capped(fill + emoji + emoji);
    expect(cut).toBe(fill);
    const fits = capped('a'.repeat(draftBudgetBytes - 2 - 4) + emoji + emoji);
    expect(fits.endsWith(emoji)).toBe(true);
    // One whole emoji fits and the second would not: it is left out, not halved.
    expect(fits).toBe('a'.repeat(draftBudgetBytes - 2 - 4) + emoji);
  });

  it('keeps an audience beside the draft, and prunes channels the person lost', () => {
    saveDrafts(2, { 7: 'x', 8: 'y' }, { 7: { net: 5, whisper: [3, 4], protected: true }, 8: { net: 5, whisper: null, protected: false } });
    saveEdit(2, 8, { message: 1, text: 'e' });
    // The net under a whisper, and whether it had come back before, are kept.
    expect(loadStored(2).targets).toEqual({ '7': { net: 5, whisper: [3, 4], protected: true }, '8': { net: 5, whisper: null, protected: false } });
    pruneStored(2, (id) => id === 7);
    expect(loadStored(2)).toEqual({ principal: 2, drafts: { '7': 'x' }, targets: { '7': { net: 5, whisper: [3, 4], protected: true } }, edits: {}, replies: {}, pending: {} });
  });

  it('removes the old snapshot when a write fails, so sent text does not come back', () => {
    saveDrafts(2, { 7: 'already sent' });
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new DOMException('full', 'QuotaExceededError');
    });
    saveDrafts(2, { 7: 'newer text' });
    expect(window.sessionStorage.getItem('conch.web.drafts')).toBeNull();
    saveDrafts(2, {});
    expect(loadStored(2).drafts).toEqual({});
  });

  it('keeps the drafts when only the pending sends do not fit (issue #3813)', () => {
    const held = new Map<string, string>();
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation((name) => held.get(name) ?? null);
    vi.spyOn(Storage.prototype, 'removeItem').mockImplementation((name) => { held.delete(name); });
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation((name, value) => {
      if (value.length > 1000) throw new DOMException('full', 'QuotaExceededError');
      held.set(name, value);
    });
    saveDrafts(2, { 7: 'half a thought' });
    savePending(2, { 7: [pending('x'.repeat(2000))] });
    expect(loadStored(2).drafts).toEqual({ '7': 'half a thought' });
    expect(loadStored(2).pending).toEqual({});
  });

  it('ignores what is stored that is not its own shape', () => {
    window.sessionStorage.setItem('conch.web.drafts', '{"principal":"x"}');
    expect(loadStored(2).drafts).toEqual({});
    window.sessionStorage.setItem('conch.web.drafts', 'not json');
    expect(loadStored(2).drafts).toEqual({});
  });

  it('works, in memory only, when storage throws', () => {
    for (const method of ['getItem', 'setItem', 'removeItem'] as const) {
      vi.spyOn(Storage.prototype, method).mockImplementation(() => {
        throw new Error('blocked');
      });
    }
    expect(() => {
      saveDrafts(2, { 7: 'x' });
      saveEdit(2, 7, { message: 1, text: 'e' });
      forgetChannelStored(2, 7);
      clearStored();
    }).not.toThrow();
    expect(loadStored(2).drafts).toEqual({});
  });
});

describe('the replies kept across a reload (issue #1080)', () => {
  it('saves by channel and root, text only, and loads for the same person', () => {
    saveReplies(2, 7, new Map([[1, 'first'], [5, 'second']]));
    saveReplies(2, 8, new Map([[3, 'other']]));
    expect(loadStored(2).replies).toEqual({ '7': { '1': 'first', '5': 'second' }, '8': { '3': 'other' } });
    expect(window.sessionStorage.getItem('conch.web.drafts')).not.toMatch(/audience|whisper|net/);
  });

  it('survives saving the drafts, and is forgotten when emptied', () => {
    saveReplies(2, 7, new Map([[1, 'first']]));
    saveDrafts(2, { 7: 'x' });
    expect(loadStored(2).replies).toEqual({ '7': { '1': 'first' } });
    saveReplies(2, 7, new Map([[1, '']]));
    saveDrafts(2, {});
    expect(window.sessionStorage.length).toBe(0);
  });

  it('is pruned with its channel, and gone at sign-out and for another person', () => {
    saveReplies(2, 7, new Map([[1, 'a']]));
    saveReplies(2, 8, new Map([[1, 'b']]));
    pruneStored(2, (id) => id === 8);
    expect(loadStored(2).replies).toEqual({ '8': { '1': 'b' } });
    forgetChannelStored(2, 8);
    expect(window.sessionStorage.length).toBe(0);
    saveReplies(2, 7, new Map([[1, 'a']]));
    expect(loadStored(3).replies).toEqual({});
    saveReplies(2, 7, new Map([[1, 'a']]));
    clearStored();
    expect(window.sessionStorage.length).toBe(0);
  });

  it('keeps each reply to the draft budget', () => {
    saveReplies(2, 7, new Map([[1, 'a'.repeat(draftBudgetBytes + 100)]]));
    expect(loadStored(2).replies['7']?.['1']?.length).toBe(draftBudgetBytes - 2);
  });

  it('with storage refused does not throw', () => {
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('refused'); });
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => { throw new Error('refused'); });
    expect(() => { saveReplies(2, 7, new Map([[1, 'a']])); }).not.toThrow();
    expect(loadStored(2).replies).toEqual({});
  });
});

describe('direct messages in the tab store', () => {
  const key = 'conch.web.drafts';
  const scope = 'https://a.example|2';
  const draft = { text: 'Draft text', fileIds: [51], edit: { message: 1, original: 'Before', text: 'After' } };
  const send = (nonce: string, at = 0, body = 'Pending text'): StoredDmPending => ({
    nonce, at: new Date(at).toISOString(), body, fileIds: [52], outcome: 'unconfirmed',
  });

  it('reads the old channel shape and leaves all its fields readable after adding DMs', () => {
    saveDrafts(2, { 7: 'channel text' }, { 7: { net: 5, whisper: [3], protected: true } });
    saveEdit(2, 7, { message: 3, text: 'channel edit', original: 'old text' });
    saveReplies(2, 7, new Map([[3, 'channel reply']]));
    savePending(2, { 7: [pending('channel send')] });
    const old = loadStored(2);
    expect(loadDmStored(2, scope)).toBeUndefined();

    saveDmStored(2, scope, 7, { draft, pending: [send('nonce')] });
    const { dms, ...channelFields } = loadStored(2);
    expect(channelFields).toEqual(old);
    expect(dms).toEqual(loadDmStored(2, scope));
    expect(dms?.drafts['7']).toEqual(draft);
    expect(dms?.pending['7']).toEqual([send('nonce')]);
    pruneStored(2, () => false);
    expect(loadDmStored(2, scope)).toEqual(dms);

    saveDrafts(2, { 7: 'a new channel draft' });
    pruneDmStored(2, scope, () => false);
    expect(loadDmStored(2, scope)).toBeUndefined();
    expect(loadStored(2).drafts).toEqual({ '7': 'a new channel draft' });
  });

  it('reads and writes only the owner’s DMs, leaving another account’s snapshot for the sign-in lifecycle', () => {
    saveDmStored(2, scope, 7, { draft });
    const before = window.sessionStorage.getItem(key);
    expect(loadDmStored(2, 'https://b.example|2')).toBeUndefined();
    expect(loadDmStored(3, scope)).toBeUndefined();
    pruneDmStored(3, scope, () => false);
    saveDmStored(3, scope, 7, { draft: { text: 'other account', fileIds: [] } });
    expect(window.sessionStorage.getItem(key)).toBe(before);
    loadStored(3);
    expect(window.sessionStorage.getItem(key)).toBeNull();
  });

  it('ignores malformed entries while keeping valid siblings and only the uploaded ids', () => {
    const good = send('good');
    window.sessionStorage.setItem(key, JSON.stringify({
      principal: 2,
      drafts: { 7: 'channel text' },
      dms: {
        scope,
        drafts: {
          7: { ...draft, filename: 'private-name.txt', bytes: 'private-bytes' },
          8: { text: 'good text', fileIds: [55, 'not an id'], edit: { message: 1, text: 'bad edit' } },
        },
        pending: { 7: [good, { ...good, nonce: 'bad at', at: 'yesterday' }, { ...good, nonce: 'bad_files', fileIds: [0] }] },
      },
    }));
    const kept = loadDmStored(2, scope);
    expect(kept?.drafts).toEqual({ 7: draft, 8: { text: 'good text', fileIds: [] } });
    expect(kept?.pending).toEqual({ 7: [good] });
    saveDmStored(2, scope, 7, { pending: [{ ...good, outcome: 'failed' }] });
    expect(window.sessionStorage.getItem(key)).not.toMatch(/private-name|private-bytes/);
    expect(loadStored(2).drafts['7']).toBe('channel text');
  });

  it('caps draft text and keeps only the newest whole sends within the byte and count limits', () => {
    const lines = Array.from({ length: maxStoredPending + 1 }, (_, index) => send(`line-${String(index)}`, index));
    saveDmStored(2, scope, 7, { draft: { ...draft, text: 'a'.repeat(draftBudgetBytes) }, pending: lines });
    const kept = loadDmStored(2, scope);
    expect(kept?.drafts['7']?.text).toHaveLength(draftBudgetBytes - 2);
    expect(kept?.pending['7']).toEqual(lines.slice(1));

    saveDmStored(2, scope, 7, { pending: [send('long', 0, 'a'.repeat(pendingBudgetBytes - 2)), send('latest', 1)] });
    expect(loadDmStored(2, scope)?.pending['7']).toEqual([send('latest', 1)]);
  });

  it('gives up DM sends, then DM drafts, before touching channel storage when full', () => {
    const set = window.sessionStorage.setItem.bind(window.sessionStorage);
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation((name, value) => {
      if (value.length > 1000) throw new DOMException('full', 'QuotaExceededError');
      set(name, value);
    });
    saveDrafts(2, { 7: 'channel text' });
    savePending(2, { 7: [pending('channel send')] });
    const channels = loadStored(2);
    saveDmStored(2, scope, 7, { draft, pending: [send('big-send', 0, 'a'.repeat(1000))] });
    expect(loadDmStored(2, scope)?.drafts['7']).toEqual(draft);
    expect(loadDmStored(2, scope)?.pending).toEqual({});
    saveDmStored(2, scope, 7, { draft: { ...draft, text: 'a'.repeat(1000) } });
    expect(loadStored(2)).toEqual(channels);

    const before = window.sessionStorage.getItem(key);
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new DOMException('full', 'QuotaExceededError'); });
    saveDmStored(2, scope, 7, { draft });
    expect(window.sessionStorage.getItem(key)).toBe(before);
  });
});
