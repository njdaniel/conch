import { describe, expect, it } from 'vitest';
import type { MessageV2 } from '../schema/message';
import type { DraftAttachment } from './attachments';
import { chatFor, chatReducer, editsKnown, initialChat, isLater, lastId, ordered, maxHeld, pageSize, canLoadOlder, oldestId, parseFrame, canUploadAgain, type ChatAction, type ChatState, type PendingSend } from './messages';

const msg = (id: number, body = `m${String(id)}`): MessageV2 => ({
  schema: 'conch.message.v2',
  id,
  channel_id: 7,
  author_id: 3,
  created_at: '2026-10-14T10:00:00Z',
  body,
});

const ready = (clientId: number, fileId: number): DraftAttachment => ({
  clientId,
  filename: `${String(clientId)}.png`,
  mediaType: 'image/png',
  size: 3,
  bytes: new Blob(['img']),
  spoiler: false,
  status: 'ready',
  attempt: 1,
  fileId,
});

const withFiles = (message: MessageV2, fileIds: number[]): MessageV2 => ({
  ...message,
  payload: { schema: 'conch.file_attachment.v1', data: { file_ids: fileIds } },
});

function run(...actions: ChatAction[]): ChatState {
  return actions.reduce(chatReducer, initialChat);
}
const ids = (state: ChatState) => ordered(chatFor(state, 'ops')).map((m) => m.id);

describe('the message store', () => {
  it('keeps messages in id order whatever order they arrive in', () => {
    const state = run(
      { type: 'historyLoaded', channel: 'ops', messages: [msg(5), msg(2)], more: false },
      { type: 'received', channel: 'ops', message: msg(9) },
      { type: 'received', channel: 'ops', message: msg(3) },
    );
    expect(ids(state)).toEqual([2, 3, 5, 9]);
    expect(lastId(chatFor(state, 'ops'))).toBe(9);
  });

  it('shows a message that arrives twice once: in history and again on the socket', () => {
    const state = run(
      { type: 'historyLoaded', channel: 'ops', messages: [msg(1), msg(2)], more: false },
      { type: 'received', channel: 'ops', message: msg(2) },
      { type: 'received', channel: 'ops', message: msg(2) },
    );
    expect(ids(state)).toEqual([1, 2]);
  });

  it('keeps channels apart', () => {
    const state = run({ type: 'received', channel: 'ops', message: msg(1) });
    expect(ordered(chatFor(state, 'dev'))).toEqual([]);
    expect(chatFor(state, null).byId.size).toBe(0);
  });

  it('shows a message as Sending, then Sent in place of the server copy, matched by id', () => {
    let state = run({ type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 1 });
    expect(chatFor(state, 'ops').pending).toEqual([{ localId: 1, channelId: 7, authorId: 3, body: 'hi', at: 1, status: 'sending', phase: 'posting', attachments: [], reconcileAfter: 0 }]);
    // The live frame wins the race with the POST's answer, and stands in
    // for the pending send at once: the message never shows twice (#490).
    state = chatReducer(state, { type: 'received', channel: 'ops', message: msg(8, 'hi'), own: true });
    expect(ids(state)).toEqual([8]);
    expect(chatFor(state, 'ops').pending).toEqual([]);
    state = chatReducer(state, { type: 'sent', channel: 'ops', localId: 1, message: msg(8, 'hi') });
    expect(ids(state)).toEqual([8]);
    expect(chatFor(state, 'ops').pending).toEqual([]);
    expect(chatFor(state, 'ops').sentIds.has(8)).toBe(true);
  });

  describe("a live frame of one's own before the POST's answer (#490)", () => {
    const net = { kind: 'net', net_id: 4 } as const;
    const whisper = (ids: number[]) => ({ kind: 'principals', principal_ids: ids }) as const;
    const withAudience = (m: MessageV2, audience: MessageV2['audience']): MessageV2 => ({ ...m, audience });

    it('takes the place of the oldest of two identical sends, and the later answers change nothing', () => {
      let state = run({ type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 1 }, { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 2 });
      state = chatReducer(state, { type: 'received', channel: 'ops', message: msg(8, 'hi'), own: true });
      expect(ids(state)).toEqual([8]);
      expect(chatFor(state, 'ops').pending.map((p) => p.localId)).toEqual([2]);
      state = chatReducer(state, { type: 'sent', channel: 'ops', localId: 1, message: msg(8, 'hi') });
      state = chatReducer(state, { type: 'received', channel: 'ops', message: msg(9, 'hi'), own: true });
      state = chatReducer(state, { type: 'sent', channel: 'ops', localId: 2, message: msg(9, 'hi') });
      expect(ids(state)).toEqual([8, 9]);
      expect(chatFor(state, 'ops').pending).toEqual([]);
    });

    it("never lets someone else's message with the same body stand in", () => {
      let state = run({ type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 1 });
      state = chatReducer(state, { type: 'received', channel: 'ops', message: msg(8, 'hi') });
      expect(chatFor(state, 'ops').pending).toHaveLength(1);
      state = chatReducer(state, { type: 'received', channel: 'ops', message: msg(8, 'hi'), own: false });
      expect(chatFor(state, 'ops').pending).toHaveLength(1);
    });

    it('requires the frozen author in live and history reconciliation despite an own flag', () => {
      const collision = { ...msg(8, 'hi'), author_id: 4 };
      let state = run({ type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 1 });
      state = chatReducer(state, { type: 'received', channel: 'ops', message: collision, own: true });
      expect(chatFor(state, 'ops').pending).toHaveLength(1);
      state = chatReducer(state, { type: 'historyLoaded', channel: 'ops', messages: [collision], more: false });
      expect(chatFor(state, 'ops').pending).toHaveLength(1);
      state = chatReducer(state, { type: 'historyLoaded', channel: 'ops', messages: [msg(9, 'hi')], more: false });
      expect(chatFor(state, 'ops').pending).toEqual([]);
    });

    it('matches the audience: the whole channel, the same net, the same people in any order', () => {
      let state = run(
        { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 1, audience: net },
        { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 2, audience: whisper([5, 3]) },
      );
      // The same body to the whole channel matches neither.
      state = chatReducer(state, { type: 'received', channel: 'ops', message: msg(7, 'hi'), own: true });
      expect(chatFor(state, 'ops').pending).toHaveLength(2);
      state = chatReducer(state, { type: 'received', channel: 'ops', message: withAudience(msg(8, 'hi'), whisper([3, 5])), own: true });
      expect(chatFor(state, 'ops').pending.map((p) => p.localId)).toEqual([1]);
      state = chatReducer(state, { type: 'received', channel: 'ops', message: withAudience(msg(9, 'hi'), net), own: true });
      expect(chatFor(state, 'ops').pending).toEqual([]);
    });

    it('matches the thread root as well as the body and audience', () => {
      let state = run(
        { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 1, threadRootId: 10 },
        { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 2, threadRootId: 11 },
      );
      state = chatReducer(state, { type: 'received', channel: 'ops', message: msg(7, 'hi'), own: true });
      expect(chatFor(state, 'ops').pending).toHaveLength(2);
      state = chatReducer(state, { type: 'received', channel: 'ops', message: { ...msg(8, 'hi'), thread_root_id: 11 }, own: true });
      expect(chatFor(state, 'ops').pending.map((pending) => [pending.localId, pending.threadRootId])).toEqual([[1, 10]]);
      state = chatReducer(state, { type: 'received', channel: 'ops', message: { ...msg(9, 'hi'), thread_root_id: 10 }, own: true });
      expect(chatFor(state, 'ops').pending).toEqual([]);
    });

    it('reconciles a reply whose delivered audience is narrower than the root audience it held', () => {
      let state = run({ type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'psst', at: 1, threadRootId: 10, audience: { kind: 'principals', principal_ids: [4, 5] } });
      state = chatReducer(state, { type: 'sendFailed', channel: 'ops', localId: 1, outcome: 'unconfirmed' });
      const delivered: MessageV2 = { ...msg(8, 'psst'), thread_root_id: 10, audience: { kind: 'principals', principal_ids: [4] } };
      state = chatReducer(state, { type: 'received', channel: 'ops', message: delivered, own: true });
      expect(chatFor(state, 'ops').pending).toEqual([]);
      expect([...chatFor(state, 'ops').byId.keys()]).toContain(8);
    });

    it('leaves a failed send in place: it was not delivered, whatever arrives', () => {
      let state = run({ type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 1 }, { type: 'sendFailed', channel: 'ops', localId: 1, outcome: 'failed' });
      state = chatReducer(state, { type: 'received', channel: 'ops', message: msg(8, 'hi'), own: true });
      expect(chatFor(state, 'ops').pending).toHaveLength(1);
    });
  });

  it('replaces the local copy when the answer comes before the frame', () => {
    let state = run({ type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 1 });
    state = chatReducer(state, { type: 'sent', channel: 'ops', localId: 1, message: msg(8, 'hi') });
    state = chatReducer(state, { type: 'received', channel: 'ops', message: msg(8, 'hi') });
    expect(ids(state)).toEqual([8]);
    expect(chatFor(state, 'ops').pending).toEqual([]);
  });

  const outcomes: ('failed' | 'unconfirmed')[] = ['failed', 'unconfirmed'];
  it.each(outcomes)('keeps a %s send in place, and sends again only on a retry', (outcome) => {
    let state = run({ type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 1 }, { type: 'sendFailed', channel: 'ops', localId: 1, outcome });
    expect(chatFor(state, 'ops').pending[0]?.status).toBe(outcome);
    expect(ids(state)).toEqual([]);
    state = chatReducer(state, { type: 'retrying', channel: 'ops', localId: 1 });
    expect(chatFor(state, 'ops').pending).toEqual([{ localId: 1, channelId: 7, authorId: 3, body: 'hi', at: 1, status: 'sending', phase: 'posting', attachments: [], reconcileAfter: 0 }]);
  });

  it('does not restart a send that is already going', () => {
    const state = run({ type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 1 });
    expect(chatReducer(state, { type: 'retrying', channel: 'ops', localId: 1 })).toEqual(state);
  });

  it('drops a dismissed send, and an answer for a send it no longer has', () => {
    let state = run({ type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 1 }, { type: 'discard', channel: 'ops', localId: 1 });
    expect(chatFor(state, 'ops').pending).toEqual([]);
    state = chatReducer(state, { type: 'sent', channel: 'ops', localId: 1, message: msg(4) });
    expect(ids(state)).toEqual([]);
  });

  it('ignores an answer after a reset', () => {
    const state = run({ type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 1 }, { type: 'reset' }, { type: 'sent', channel: 'ops', localId: 1, message: msg(4) });
    expect(state).toEqual(initialChat);
  });

  it('numbers local sends apart', () => {
    const state = run({ type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'a', at: 1 }, { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'b', at: 2 });
    expect(chatFor(state, 'ops').pending.map((p) => p.localId)).toEqual([1, 2]);
  });

  it('merges an older page by id and ends when the server has no more', () => {
    const state = run({ type: 'historyLoaded', channel: 'ops', messages: [msg(5), msg(6)], more: true }, { type: 'olderLoaded', channel: 'ops', messages: [msg(3), msg(4), msg(5)], more: false });
    expect(ids(state)).toEqual([3, 4, 5, 6]);
    expect(oldestId(chatFor(state, 'ops'))).toBe(3);
    expect(canLoadOlder(chatFor(state, 'ops'))).toBe(false);
  });

  it('offers another older page exactly while it fits within maxHeld', () => {
    const holding = (n: number) =>
      chatFor(run({ type: 'historyLoaded', channel: 'ops', messages: Array.from({ length: n }, (_, i) => msg(i + 1)), more: true }), 'ops');
    expect(canLoadOlder(holding(maxHeld - pageSize))).toBe(true);
    expect(canLoadOlder(holding(maxHeld - pageSize + 1))).toBe(false);
    expect(canLoadOlder(holding(maxHeld))).toBe(false);
  });

  it('counts a dropped frame', () => {
    expect(chatFor(run({ type: 'dropped', channel: 'ops' }, { type: 'dropped', channel: 'ops' }), 'ops').dropped).toBe(2);
  });
});

describe('attachment sends and reconciliation', () => {
  it('freezes local attachments and their uploaded ids in composer order', () => {
    const attachments = [ready(1, 90), ready(2, 42)];
    const state = run({ type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'caption', at: 1, attachments, requestId: 'send-a' });
    expect(chatFor(state, 'ops').pending[0]).toMatchObject({
      body: 'caption',
      status: 'sending',
      phase: 'posting',
      attachments,
      payload: { schema: 'conch.file_attachment.v1', data: { file_ids: [90, 42] } },
      reconcileAfter: 0,
      requestId: 'send-a',
    });
    expect(chatFor(state, 'ops').pending[0]?.attachments[0]?.bytes).toBe(attachments[0]?.bytes);
  });

  it.each(['failed', 'unconfirmed'] as const)('retains ready uploads and their payload after a %s post and retry', (outcome) => {
    let state = run(
      { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: '', at: 1, attachments: [ready(1, 90), ready(2, 42)] },
      { type: 'sendFailed', channel: 'ops', localId: 1, outcome },
    );
    expect(chatFor(state, 'ops').pending[0]).toMatchObject({
      status: outcome,
      phase: outcome,
      attachments: [{ fileId: 90 }, { fileId: 42 }],
      payload: { schema: 'conch.file_attachment.v1', data: { file_ids: [90, 42] } },
    });
    state = chatReducer(state, { type: 'retrying', channel: 'ops', localId: 1 });
    expect(chatFor(state, 'ops').pending[0]).toMatchObject({
      status: 'sending',
      phase: 'posting',
      payload: { schema: 'conch.file_attachment.v1', data: { file_ids: [90, 42] } },
    });
  });

  it('matches the whole payload as well as body and audience, including file order', () => {
    let state = run({ type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'files', at: 1, attachments: [ready(1, 90), ready(2, 42)] });
    state = chatReducer(state, { type: 'received', channel: 'ops', message: withFiles(msg(8, 'files'), [90]), own: true });
    expect(chatFor(state, 'ops').pending).toHaveLength(1);
    state = chatReducer(state, { type: 'received', channel: 'ops', message: withFiles(msg(9, 'files'), [42, 90]), own: true });
    expect(chatFor(state, 'ops').pending).toHaveLength(1);
    state = chatReducer(state, { type: 'received', channel: 'ops', message: msg(10, 'files'), own: true });
    expect(chatFor(state, 'ops').pending).toHaveLength(1);
    state = chatReducer(state, { type: 'received', channel: 'ops', message: withFiles(msg(11, 'files'), [90, 42]), own: true });
    expect(chatFor(state, 'ops').pending).toEqual([]);
    expect(ids(state)).toEqual([8, 9, 10, 11]);
  });

  it('knows a send by its files after the text was edited, and a text alone only by the text (issue #3943)', () => {
    const files = run(
      { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'files', at: 1, attachments: [ready(1, 90)] },
      { type: 'historyLoaded', channel: 'ops', messages: [withFiles({ ...msg(8, 'edited'), edited_at: '2026-10-14T11:00:00Z' }, [90])], more: false },
    );
    expect(chatFor(files, 'ops').pending).toEqual([]);
    const text = run(
      { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'text', at: 1 },
      { type: 'historyLoaded', channel: 'ops', messages: [msg(8, 'edited')], more: false },
    );
    expect(chatFor(text, 'ops').pending).toHaveLength(1);
  });

  it('puts a new upload in the place of a lost one, and can only upload again what it still has (issue #3943)', () => {
    let state = run(
      { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'files', at: 1, attachments: [ready(1, 90), ready(2, 42)] },
      { type: 'sendFailed', channel: 'ops', localId: 1, outcome: 'failed', lost: [90] },
    );
    const send = () => chatFor(state, 'ops').pending[0] as PendingSend;
    expect(canUploadAgain(send())).toBe(true);
    expect(canUploadAgain({ ...send(), attachments: [] })).toBe(false);
    state = chatReducer(state, { type: 'uploadedAgain', channel: 'ops', localId: 1, was: 90, fileId: 95 });
    expect(send()).toMatchObject({ lost: [], attachments: [{ fileId: 95 }, { fileId: 42 }], payload: { data: { file_ids: [95, 42] } } });
  });

  it('does not reconcile against an identical message at or before the send baseline', () => {
    let state = run(
      { type: 'historyLoaded', channel: 'ops', messages: [msg(4, 'hi')], more: false },
      { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 1 },
      { type: 'sendFailed', channel: 'ops', localId: 1, outcome: 'unconfirmed' },
    );
    expect(chatFor(state, 'ops').pending[0]?.reconcileAfter).toBe(4);
    state = chatReducer(state, { type: 'received', channel: 'ops', message: msg(4, 'hi'), own: true });
    expect(chatFor(state, 'ops').pending).toHaveLength(1);
    state = chatReducer(state, { type: 'received', channel: 'ops', message: msg(5, 'hi'), own: true });
    expect(chatFor(state, 'ops').pending).toEqual([]);
    expect(chatFor(state, 'ops').sentIds.has(5)).toBe(true);
  });

  it('settles an unconfirmed send from a later history page while reconciling', () => {
    let state = run(
      { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 1 },
      { type: 'sendFailed', channel: 'ops', localId: 1, outcome: 'unconfirmed' },
      { type: 'reconciling', channel: 'ops', localId: 1 },
    );
    expect(chatFor(state, 'ops').pending[0]).toMatchObject({ status: 'sending', phase: 'reconciling' });
    state = chatReducer(state, { type: 'historyLoaded', channel: 'ops', messages: [msg(8, 'hi')], more: false });
    expect(chatFor(state, 'ops').pending).toEqual([]);
    expect(ids(state)).toEqual([8]);
    expect(chatFor(state, 'ops').sentIds.has(8)).toBe(true);
  });

  it('returns to unconfirmed when reconciliation cannot read history', () => {
    let state = run(
      { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 1 },
      { type: 'sendFailed', channel: 'ops', localId: 1, outcome: 'unconfirmed' },
      { type: 'reconciling', channel: 'ops', localId: 1 },
      { type: 'reconciliationFailed', channel: 'ops', localId: 1 },
    );
    expect(chatFor(state, 'ops').pending[0]).toMatchObject({ status: 'unconfirmed', phase: 'unconfirmed' });
    state = chatReducer(state, { type: 'retrying', channel: 'ops', localId: 1 });
    expect(chatFor(state, 'ops').pending[0]).toMatchObject({ status: 'sending', phase: 'posting', reconcileAfter: 0 });
  });

  it('reconciles identical unconfirmed sends one server message at a time', () => {
    const state = run(
      { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'same', at: 1 },
      { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'same', at: 2 },
      { type: 'sendFailed', channel: 'ops', localId: 1, outcome: 'unconfirmed' },
      { type: 'sendFailed', channel: 'ops', localId: 2, outcome: 'unconfirmed' },
      { type: 'historyLoaded', channel: 'ops', messages: [msg(8, 'same'), msg(9, 'same')], more: false },
    );
    expect(chatFor(state, 'ops').pending).toEqual([]);
    expect([...chatFor(state, 'ops').sentIds].sort((a, b) => a - b)).toEqual([8, 9]);
  });

  it('never lets concurrent identical sends consume one server id across repeated actions', () => {
    let state = run(
      { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'same', at: 1 },
      { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'same', at: 2 },
      { type: 'sendFailed', channel: 'ops', localId: 1, outcome: 'unconfirmed' },
      { type: 'sendFailed', channel: 'ops', localId: 2, outcome: 'unconfirmed' },
      { type: 'historyLoaded', channel: 'ops', messages: [msg(8, 'same')], more: false },
    );
    expect(chatFor(state, 'ops').pending.map((p) => p.localId)).toEqual([2]);
    state = chatReducer(state, { type: 'historyLoaded', channel: 'ops', messages: [msg(8, 'same')], more: false });
    state = chatReducer(state, { type: 'received', channel: 'ops', message: msg(8, 'same'), own: true });
    state = chatReducer(state, { type: 'sent', channel: 'ops', localId: 2, message: msg(8, 'same') });
    expect(chatFor(state, 'ops').pending.map((p) => p.localId)).toEqual([2]);
    expect([...chatFor(state, 'ops').sentIds]).toEqual([8]);
  });

  it('rejects late answers from a reset send whose local id has been reused', () => {
    let state = run(
      { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'old', at: 1, requestId: 'old-request' },
      { type: 'reset' },
      { type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'new', at: 2, requestId: 'new-request' },
      { type: 'sent', channel: 'ops', localId: 1, message: msg(8, 'old'), requestId: 'old-request' },
      { type: 'sendFailed', channel: 'ops', localId: 1, outcome: 'failed', requestId: 'old-request' },
    );
    expect(ids(state)).toEqual([]);
    expect(chatFor(state, 'ops').pending[0]).toMatchObject({ body: 'new', status: 'sending', requestId: 'new-request' });
    state = chatReducer(state, { type: 'sent', channel: 'ops', localId: 1, message: msg(9, 'new'), requestId: 'new-request' });
    expect(ids(state)).toEqual([9]);
    expect(chatFor(state, 'ops').pending).toEqual([]);
  });

  it('does not retry or discard a keyed send without its request id', () => {
    const state = run({ type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'hi', at: 1, requestId: 'mine' });
    expect(chatReducer(state, { type: 'retrying', channel: 'ops', localId: 1 })).toEqual(state);
    expect(chatReducer(state, { type: 'discard', channel: 'ops', localId: 1 })).toEqual(state);
  });
});

describe('the held messages are bounded', () => {
  it('keeps the newest maxHeld, says it dropped some, and never touches a pending send', () => {
    const many = Array.from({ length: maxHeld + 5 }, (_, i) => msg(i + 1));
    let state = run({ type: 'sending', channelId: 7, authorId: 3, channel: 'ops', body: 'mine', at: 1 }, { type: 'historyLoaded', channel: 'ops', messages: many, more: false });
    state = chatReducer(state, { type: 'received', channel: 'ops', message: msg(maxHeld + 6) });
    const held = ids(state);
    expect(held).toHaveLength(maxHeld);
    expect(held[0]).toBe(7);
    expect(held.at(-1)).toBe(maxHeld + 6);
    expect(chatFor(state, 'ops').trimmed).toBe(true);
    expect(chatFor(state, 'ops').pending).toHaveLength(1);
  });
  it('does not say so when nothing was dropped', () => {
    expect(chatFor(run({ type: 'received', channel: 'ops', message: msg(1) }), 'ops').trimmed).toBe(false);
  });
});

describe('parseFrame', () => {
  it('ignores an extra key (issue #1534)', () => {
    expect(parseFrame(JSON.stringify({ ...msg(1), extra: 1 }), 7)).toEqual(msg(1));
  });

  it('reads a message of this channel', () => {
    expect(parseFrame(JSON.stringify(msg(1)), 7)).toEqual(msg(1));
  });
  const bad: [string, unknown][] = [
    ['text that is not JSON', 'not json'],
    ['a binary frame', new ArrayBuffer(2)],
    ['another schema', JSON.stringify({ ...msg(1), schema: 'conch.message.v1' })],
    ['a missing id', JSON.stringify({ ...msg(1), id: undefined })],
    ['another channel', JSON.stringify({ ...msg(1), channel_id: 8 })],
  ];
  it.each(bad)('refuses %s', (_name, data) => {
    expect(parseFrame(data, 7)).toBeNull();
  });
});

describe.each(['received', 'removed'] as const)('%s removals', (type) => {
  const tombstone = (id: number): MessageV2 => ({ ...msg(id, 'This message was removed by its author.'), removed: true });
  const remove = (id: number): ChatAction => ({ type, channel: 'ops', message: tombstone(id) });
  const start: ChatAction = { type: 'historyLoaded', channel: 'ops', messages: [msg(5), msg(6)], more: true };

  it('only remembers a removal below the oldest message held', () => {
    const state = run(start, remove(3));
    const chat = chatFor(state, 'ops');
    expect(ids(state)).toEqual([5, 6]);
    expect(oldestId(chat)).toBe(5);
    expect(chat.removed?.get(3)).toEqual(tombstone(3));
  });

  it('shows a stale older page as removed after a removal below the oldest message held', () => {
    let state = run(start, remove(3));
    expect(ids(state)).toEqual([5, 6]);
    state = chatReducer(state, { type: 'olderLoaded', channel: 'ops', messages: [msg(2), msg(3, 'original text'), msg(4)], more: false });
    expect(ids(state)).toEqual([2, 3, 4, 5, 6]);
    expect(chatFor(state, 'ops').byId.get(3)).toEqual(tombstone(3));
    expect(chatFor(state, 'ops').byId.get(3)?.body).not.toBe('original text');
  });

  it('replaces a held message with its removal', () => {
    const state = run(start, remove(5));
    expect(ids(state)).toEqual([5, 6]);
    expect(chatFor(state, 'ops').byId.get(5)).toEqual(tombstone(5));
  });

  it('shows a removal newer than everything held', () => {
    const state = run(start, remove(7));
    expect(ids(state)).toEqual([5, 6, 7]);
    expect(chatFor(state, 'ops').byId.get(7)).toEqual(tombstone(7));
  });

  it('shows a removal when nothing is held', () => {
    const state = run({ type: 'historyLoaded', channel: 'ops', messages: [], more: false }, remove(3));
    expect(ids(state)).toEqual([3]);
    expect(chatFor(state, 'ops').byId.get(3)).toEqual(tombstone(3));
  });

  it('remembers two removals below the oldest message held in a row', () => {
    let state = run(start, remove(3), remove(4));
    expect(ids(state)).toEqual([5, 6]);
    state = chatReducer(state, { type: 'olderLoaded', channel: 'ops', messages: [msg(3, 'first original'), msg(4, 'second original')], more: false });
    expect(ids(state)).toEqual([3, 4, 5, 6]);
    expect(chatFor(state, 'ops').byId.get(3)).toEqual(tombstone(3));
    expect(chatFor(state, 'ops').byId.get(4)).toEqual(tombstone(4));
  });

  it('keeps a removal below the oldest message held when a page is trimmed', () => {
    const many = Array.from({ length: maxHeld - 1 }, (_, i) => msg(i + 2));
    let state = run({ type: 'historyLoaded', channel: 'ops', messages: many, more: true }, remove(1));
    expect(ids(state)).toEqual(Array.from({ length: maxHeld - 1 }, (_, i) => i + 2));
    state = chatReducer(state, { type: 'received', channel: 'ops', message: msg(maxHeld + 1) });
    state = chatReducer(state, { type: 'received', channel: 'ops', message: msg(maxHeld + 2) });
    expect(chatFor(state, 'ops').trimmed).toBe(true);
    expect(ids(state)).toEqual(Array.from({ length: maxHeld }, (_, i) => i + 3));
    state = chatReducer(state, { type: 'olderLoaded', channel: 'ops', messages: [msg(1, 'original text')], more: false });
    expect(chatFor(state, 'ops').byId.get(1)).toEqual(tombstone(1));
  });
});

describe('one page read again after a break (issue #3815)', () => {
  const start: ChatAction = { type: 'historyLoaded', channel: 'ops', messages: [msg(1), msg(2), msg(3)], more: false };
  const part = (messages: readonly MessageV2[], more: boolean): ChatAction => ({ type: 'historyRefreshed', channel: 'ops', messages, more, since: 3, part: true });

  it('keeps everything held when the page has only newer messages', () => {
    expect(ids(run(start, part([msg(4), msg(5)], true)))).toEqual([1, 2, 3, 4, 5]);
  });

  it('drops what it answers for and lacks, down to its own oldest message', () => {
    expect(ids(run(start, part([msg(2), msg(4)], true)))).toEqual([1, 2, 4]);
    expect(ids(run(start, part([msg(4)], false)))).toEqual([4]);
  });
});

// Message editing (issue #845, docs/design/message-editing.md §7.1): a copy of
// a message replaces the one held only if its edited_at is the same or later,
// absent counting as earliest; an edit of a message not held is not a new one.
describe('edits', () => {
  const edited = (id: number, body: string, at: string): MessageV2 => ({ ...msg(id, body), edited_at: at });
  const body = (state: ChatState, id: number) => chatFor(state, 'ops').byId.get(id)?.body;

  it('takes an edit frame that comes after the original', () => {
    const state = run(
      { type: 'historyLoaded', channel: 'ops', messages: [msg(1, 'helo')], more: false },
      { type: 'received', channel: 'ops', message: edited(1, 'hello', '2026-10-14T10:01:00Z') },
    );
    expect(body(state, 1)).toBe('hello');
    expect(chatFor(state, 'ops').byId.get(1)?.edited_at).toBe('2026-10-14T10:01:00Z');
  });

  it('keeps an edit that came before a stale copy of the original: a frame, then the history page read before it', () => {
    const state = run(
      { type: 'historyLoaded', channel: 'ops', messages: [msg(1, 'helo')], more: false },
      { type: 'received', channel: 'ops', message: edited(1, 'hello', '2026-10-14T10:01:00Z') },
      { type: 'historyLoaded', channel: 'ops', messages: [msg(1, 'helo'), msg(2)], more: false },
      { type: 'received', channel: 'ops', message: msg(1, 'helo') },
      { type: 'olderLoaded', channel: 'ops', messages: [msg(1, 'helo')], more: false },
    );
    expect(body(state, 1)).toBe('hello');
    expect(ids(state)).toEqual([1, 2]);
  });

  it('keeps the later of two edits whatever order they arrive in', () => {
    const second = edited(1, 'third text', '2026-10-14T10:02:00.500Z');
    const first = edited(1, 'second text', '2026-10-14T10:02:00.000Z');
    const state = run(
      { type: 'historyLoaded', channel: 'ops', messages: [msg(1, 'first text')], more: false },
      { type: 'received', channel: 'ops', message: second },
      { type: 'received', channel: 'ops', message: first },
      { type: 'edited', channel: 'ops', message: first },
    );
    expect(body(state, 1)).toBe('third text');
  });

  it('takes a copy with the same edited_at (a replay overlap)', () => {
    const copy = edited(1, 'hello', '2026-10-14T10:01:00Z');
    const state = run(
      { type: 'historyLoaded', channel: 'ops', messages: [copy], more: false },
      { type: 'received', channel: 'ops', message: copy },
    );
    expect(body(state, 1)).toBe('hello');
    expect(ids(state)).toEqual([1]);
  });

  it('drops an edit frame for a message it does not hold, and never appends it', () => {
    const state = run(
      { type: 'historyLoaded', channel: 'ops', messages: [msg(5), msg(6)], more: false },
      { type: 'received', channel: 'ops', message: edited(3, 'not ours to show', '2026-10-14T10:01:00Z') },
      { type: 'edited', channel: 'ops', message: edited(9, 'nor this', '2026-10-14T10:01:00Z') },
    );
    expect(ids(state)).toEqual([5, 6]);
    expect(lastId(chatFor(state, 'ops'))).toBe(6);
  });

  it('drops an edit for a channel it holds nothing of', () => {
    const state = run({ type: 'edited', channel: 'ops', message: edited(1, 'x', '2026-10-14T10:01:00Z') });
    expect(state.channels['ops']).toBeUndefined();
  });

  it('shows a new message that was already edited when the socket first sent it (a replay after a reconnect)', () => {
    const state = run(
      { type: 'historyLoaded', channel: 'ops', messages: [msg(5)], more: false },
      { type: 'received', channel: 'ops', message: edited(6, 'posted and fixed while away', '2026-10-14T10:01:00Z') },
    );
    expect(ids(state)).toEqual([5, 6]);
    expect(body(state, 6)).toBe('posted and fixed while away');
  });

  it('never lets an edit stand for a pending send', () => {
    const state = run(
      { type: 'historyLoaded', channel: 'ops', messages: [msg(5, 'before'), msg(6, 'other words')], more: false },
      { type: 'sending', channel: 'ops', channelId: 7, authorId: 3, body: 'same words', at: 1 },
      { type: 'received', channel: 'ops', message: msg(7, 'something else'), own: true },
      { type: 'received', channel: 'ops', message: edited(7, 'same words', '2026-10-14T10:01:00Z'), own: true },
    );
    expect(chatFor(state, 'ops').pending).toHaveLength(1);
  });

  it('applies the POST answer only when nothing later is held', () => {
    const state = run(
      { type: 'historyLoaded', channel: 'ops', messages: [], more: false },
      { type: 'sending', channel: 'ops', channelId: 7, authorId: 3, body: 'mine', at: 1 },
      // Not own: the frame does not settle the send, so the POST answer does.
      { type: 'received', channel: 'ops', message: msg(1, 'mine') },
      { type: 'received', channel: 'ops', message: edited(1, 'mine, fixed', '2026-10-14T10:01:00Z') },
      { type: 'sent', channel: 'ops', localId: 1, message: msg(1, 'mine') },
    );
    expect(body(state, 1)).toBe('mine, fixed');
  });
});

describe('isLater', () => {
  it('orders copies by edited_at, absent first', () => {
    const a = msg(1);
    const b = { ...msg(1), edited_at: '2026-10-14T10:01:00Z' };
    expect(isLater(b, a)).toBe(true);
    expect(isLater(a, b)).toBe(false);
    expect(isLater(a, a)).toBe(true);
    expect(isLater(b, b)).toBe(true);
  });
});

describe('a lost channel (issue #1027)', () => {
  it('is forgotten whole, so a later channel of the same name starts empty', () => {
    let state = chatReducer(initialChat, { type: 'historyLoaded', channel: 'ops', messages: [msg(1), msg(2)], more: false });
    state = chatReducer(state, { type: 'historyLoaded', channel: 'dev', messages: [msg(3)], more: false });
    state = chatReducer(state, { type: 'forget', channel: 'ops' });
    expect(ordered(chatFor(state, 'ops'))).toEqual([]);
    expect(chatFor(state, 'ops')).toEqual(chatFor(initialChat, 'ops'));
    expect(ordered(chatFor(state, 'dev')).map((x) => x.id)).toEqual([3]);
    expect(chatReducer(state, { type: 'forget', channel: 'nowhere' })).toBe(state);
  });
});

// Counting edits (issue #1031): the distinct edited_at values seen for a
// message, however they arrive.
describe('known edits', () => {
  const edited = (id: number, n: number): MessageV2 => ({ ...msg(id), edited_at: `2026-10-14T10:${String(n).padStart(2, '0')}:00Z` });
  const known = (state: ChatState, id = 1) => editsKnown(chatFor(state, 'ops'), id);
  const start: ChatAction = { type: 'historyLoaded', channel: 'ops', messages: [msg(1)], more: false };

  it('counts own saves, frames and a re-read once each', () => {
    const state = run(
      start,
      { type: 'edited', channel: 'ops', message: edited(1, 1) },
      { type: 'received', channel: 'ops', message: edited(1, 2) },
      { type: 'historyLoaded', channel: 'ops', messages: [edited(1, 2)], more: false },
    );
    expect(known(state)).toBe(2);
  });

  it('does not count the same edit twice: a replay, the save and its frame, an older page', () => {
    const state = run(
      start,
      { type: 'edited', channel: 'ops', message: edited(1, 1) },
      { type: 'received', channel: 'ops', message: edited(1, 1) },
      { type: 'edited', channel: 'ops', message: edited(1, 1) },
      { type: 'olderLoaded', channel: 'ops', messages: [edited(1, 1)], more: false },
    );
    expect(known(state)).toBe(1);
  });

  it('counts an edit that arrives out of order, and a message never edited as none', () => {
    const state = run(start, { type: 'edited', channel: 'ops', message: edited(1, 2) }, { type: 'edited', channel: 'ops', message: edited(1, 1) });
    expect(known(state)).toBe(2);
    expect(chatFor(state, 'ops').byId.get(1)?.edited_at).toBe('2026-10-14T10:02:00Z');
    expect(known(state, 2)).toBe(0);
  });

  it('keeps counting across a re-read that replaces the messages', () => {
    const state = run(
      start,
      ...[1, 2, 3].map((n): ChatAction => ({ type: 'edited', channel: 'ops', message: edited(1, n) })),
      { type: 'historyLoaded', channel: 'ops', messages: [edited(1, 3)], more: false },
    );
    expect(known(state)).toBe(3);
  });

  it('marks a message final once, and ignores a channel it does not hold', () => {
    const state = run(start, { type: 'editFinal', channel: 'ops', id: 1 }, { type: 'editFinal', channel: 'ops', id: 1 });
    expect([...chatFor(state, 'ops').final]).toEqual([1]);
    expect(chatFor(run({ type: 'editFinal', channel: 'ops', id: 1 }), 'ops').final.size).toBe(0);
  });

  it('prunes counts and final marks of messages evicted past maxHeld, keeping those held', () => {
    const many = Array.from({ length: maxHeld }, (_, i) => msg(i + 1));
    const state = run(
      { type: 'historyLoaded', channel: 'ops', messages: many, more: true },
      { type: 'edited', channel: 'ops', message: edited(1, 1) },
      { type: 'edited', channel: 'ops', message: edited(maxHeld, 1) },
      { type: 'editFinal', channel: 'ops', id: 1 },
      { type: 'received', channel: 'ops', message: msg(maxHeld + 1) },
    );
    const chat = chatFor(state, 'ops');
    expect(chat.byId.has(1)).toBe(false);
    expect(editsKnown(chat, 1)).toBe(0);
    expect(chat.final.has(1)).toBe(false);
    expect(editsKnown(chat, maxHeld)).toBe(1);
  });

  it('a history reload keeps the counts of the messages it reloads', () => {
    const state = run(
      start,
      { type: 'edited', channel: 'ops', message: edited(1, 1) },
      { type: 'editFinal', channel: 'ops', id: 1 },
      { type: 'historyLoaded', channel: 'ops', messages: [msg(1)], more: false },
    );
    expect(known(state)).toBe(1);
    expect(chatFor(state, 'ops').final.has(1)).toBe(true);
  });
});
