import { describe, expect, it, vi } from 'vitest';
import { isAbsolute, join } from 'node:path';

import type { Feeds } from '../../main/api/feeds.ts';
import type { Service } from '../../main/api/service.ts';
import { DocumentGate } from '../../main/document.ts';
import { Files, MAX_DOWNLOAD_BYTES, MAX_UPLOAD_BYTES, type FilesDeps } from '../../main/files.ts';
import { Client, type Send } from '../../main/api/client.ts';
import { Session } from '../../main/api/session.ts';
import { Ipc, type ContentsLike, type FrameLike, type InstalledApi, type InvitesApi, type NotificationsApi, type ProfilesApi, type VoiceApi, type SettingsApi } from '../../main/ipc.ts';
import dmFile from '../../../pkg/schema/testdata/dm-file-v1.json';
import { AVATAR_MEDIA_TYPE, MAX_AVATAR_UPLOAD_BYTES } from '../../../web/src/schema/generated.ts';

function fixture(realFiles?: Files) {
  const main: FrameLike = { frameToken: 'f', parent: null, detached: false, url: 'conch-app://ui/' };
  const contents: ContentsLike = { mainFrame: main, isDestroyed: () => false };
  const gate = new DocumentGate();
  gate.begin();
  gate.commit(main);
  const calls: [string, unknown[]][] = [];
  const files = {
    upload: (...a: unknown[]) => (calls.push(['upload', a]), Promise.resolve({ kind: 'none' })),
    download: (...a: unknown[]) => (calls.push(['download', a]), Promise.resolve({ kind: 'none' })),
    save: (...a: unknown[]) => (calls.push(['save', a]), Promise.resolve('cancelled')),
    putAvatar: (...a: unknown[]) => (calls.push(['putAvatar', a]), Promise.resolve({ kind: 'none' })),
  } as unknown as Files;
  const input = { recent: false, asked: [] as number[] };
  const logs: string[] = [];
  const ipc = new Ipc({
    owned: () => contents,
    gate,
    service: {} as Service,
    feeds: {} as Feeds,
    files: realFiles ?? files,
    profiles: {} as ProfilesApi,
    voice: {} as VoiceApi, settings: {} as SettingsApi,
    installed: {} as InstalledApi,
    invites: {} as InvitesApi,
    notifications: {} as NotificationsApi,
    gestures: {
      take: (_c, within) => {
        input.asked.push(within);
        return input.recent ? 'pointer' : null;
      },
    },
    now: () => 1,
    log: (l) => logs.push(l),
  });
  const event = { sender: contents, senderFrame: main };
  return { ipc, event, calls, input, logs };
}

const upload = (over: Record<string, unknown> = {}) => ({ channel: 'general', filename: 'a.png', mediaType: 'image/png', data: Buffer.from([1, 2]).toString('base64'), ...over });

describe('the avatar functions', () => {
  const version = 'a'.repeat(64);
  const origin = 'https://a.example';

  function withFiles(client: FilesDeps['client'], session = new Session()) {
    const files = new Files({
      client,
      session,
      chooseSavePath: () => Promise.resolve(null),
      writeFile: () => Promise.resolve(),
      downloadsDir: () => process.cwd(),
      join,
      isAbsolute,
      log: () => undefined,
    });
    return { ...fixture(files), files };
  }

  function withClient(fetch: typeof globalThis.fetch) {
    const session = new Session();
    session.setOrigin(origin);
    session.adopt('main-only-bearer');
    return withFiles(new Client({ fetch, session }), session);
  }

  it('routes all three operations with main’s bearer and returns only the avatar answers', async () => {
    const bytes = new Uint8Array([1, 2]);
    const etag = `"${'b'.repeat(64)}"`;
    const avatar = { principal_id: 7, sha256: version, media_type: AVATAR_MEDIA_TYPE, width: 256, height: 256, size: 2, created_at: '2026-12-08T06:00:00Z' };
    const fetch = vi.fn<typeof globalThis.fetch>()
      .mockResolvedValueOnce(new Response(bytes, { headers: { ETag: etag } }))
      .mockResolvedValueOnce(Response.json(avatar))
      .mockResolvedValueOnce(new Response(null, { status: 204 }));
    const { ipc, event } = withClient(fetch);

    expect(await ipc.invoke(event, 'avatarBytes', [7, version])).toEqual({ ok: true, value: { kind: 'bytes', data: 'AQI=', etag } });
    expect(await ipc.invoke(event, 'putAvatar', [7, 'AQI='])).toEqual({ ok: true, value: { kind: 'reply', status: 200, body: avatar } });
    expect(await ipc.invoke(event, 'deleteAvatar', [7])).toEqual({ ok: true, value: { kind: 'reply', status: 204 } });

    const path = `${origin}/v1/principals/7/avatar`;
    expect(fetch.mock.calls.map(([url, init]) => [url, init?.method, new Headers(init?.headers).get('Authorization')])).toEqual([
      [`${path}?v=${version}`, 'GET', 'Bearer main-only-bearer'],
      [path, 'PUT', 'Bearer main-only-bearer'],
      [path, 'DELETE', 'Bearer main-only-bearer'],
    ]);
    const put = fetch.mock.calls[1]?.[1];
    expect(put?.body).toEqual(bytes);
    expect(new Headers(put?.headers).get('Content-Type')).toBe(AVATAR_MEDIA_TYPE);
    expect(fetch.mock.calls[2]?.[1]?.body).toBeUndefined();
  });

  it('accepts a body at the avatar cap and refuses one byte more', async () => {
    const { ipc, event, calls } = fixture();
    const atCap = Buffer.alloc(MAX_AVATAR_UPLOAD_BYTES).toString('base64');
    const overCap = Buffer.alloc(MAX_AVATAR_UPLOAD_BYTES + 1).toString('base64');
    expect((await ipc.invoke(event, 'putAvatar', [7, atCap])).ok).toBe(true);
    expect(await ipc.invoke(event, 'putAvatar', [7, overCap])).toEqual({ ok: false, kind: 'refused' });
    expect(calls).toHaveLength(1);
    expect(calls[0]?.[1][1]).toHaveLength(MAX_AVATAR_UPLOAD_BYTES);
  });

  it('refuses an oversized avatar upload in Files before sending a request', async () => {
    const send = vi.fn<FilesDeps['client']['send']>();
    const { files } = withFiles({ send });
    expect(await files.putAvatar(7, new Uint8Array(MAX_AVATAR_UPLOAD_BYTES + 1))).toEqual({ kind: 'none', reason: 'oversize' });
    expect(send).not.toHaveBeenCalled();
  });

  it('refuses an empty avatar upload at the IPC boundary before sending a request', async () => {
    const send = vi.fn<FilesDeps['client']['send']>();
    const { ipc, event } = withFiles({ send });
    expect(await ipc.invoke(event, 'putAvatar', [7, ''])).toEqual({ ok: false, kind: 'refused' });
    expect(send).not.toHaveBeenCalled();
  });

  it('uses the avatar byte cap and the attachment download timeout for an avatar', async () => {
    const send = vi.fn<FilesDeps['client']['send']>().mockResolvedValue({ kind: 'none', reason: 'oversize' });
    const { ipc, event } = withFiles({ send });
    const oversized = { ok: true, value: { kind: 'none', reason: 'oversize' } };
    expect(await ipc.invoke(event, 'avatarBytes', [7, version])).toEqual(oversized);
    expect(await ipc.invoke(event, 'downloadFile', [7])).toEqual(oversized);
    const [avatarRequest, fileRequest] = send.mock.calls.map(([request]) => request);
    expect(avatarRequest).toMatchObject({ download: { maxBytes: MAX_AVATAR_UPLOAD_BYTES }, timeoutMs: 120_000 });
    expect(fileRequest?.download).toEqual({ maxBytes: MAX_DOWNLOAD_BYTES });
    expect(avatarRequest?.timeoutMs).toBe(fileRequest?.timeoutMs);
  });

  it('refuses an oversized avatar response, even without Content-Length', async () => {
    const stream = new ReadableStream({
      start(controller) {
        controller.enqueue(new Uint8Array(MAX_AVATAR_UPLOAD_BYTES + 1));
        controller.close();
      },
    });
    const { ipc, event } = withClient(() => Promise.resolve(new Response(stream)));
    expect(await ipc.invoke(event, 'avatarBytes', [7, version])).toEqual({ ok: true, value: { kind: 'none', reason: 'oversize' } });
  });

  it.each([
    ['weak', `W/"${'b'.repeat(64)}"`],
    ['uppercase', `"${'B'.repeat(64)}"`],
  ])('drops a %s ETag from an avatar download', async (_kind, etag) => {
    const { ipc, event } = withClient(() => Promise.resolve(new Response(new Uint8Array([1, 2]), { headers: { ETag: etag } })));
    expect(await ipc.invoke(event, 'avatarBytes', [7, version])).toEqual({ ok: true, value: { kind: 'bytes', data: 'AQI=' } });
  });

  it('refuses malformed avatar arguments and keeps dedicated and unknown operations out of the generic bridge', async () => {
    const fetch = vi.fn<typeof globalThis.fetch>();
    const { ipc, event } = withClient(fetch);
    const refused = { ok: false, kind: 'refused' };
    expect(await ipc.invoke(event, 'avatarBytes', [7, `${version}&extra=1`])).toEqual(refused);
    expect(await ipc.invoke(event, 'putAvatar', [7, 'bad%'])).toEqual(refused);
    expect(await ipc.invoke(event, 'deleteAvatar', ['7'])).toEqual(refused);
    expect(await ipc.invoke(event, 'avatarUpload', [7, 'AQI='])).toEqual(refused);
    for (const operation of ['avatarBytes', 'putAvatar', 'deleteAvatar', 'avatarUpload']) {
      expect(await ipc.invoke(event, 'request', [{ operation, params: { id: 7 } }])).toEqual(refused);
    }
    expect(fetch).not.toHaveBeenCalled();
  });
});

describe('the attachment functions', () => {
  it('validates and sends DM attachment requests through the same capped byte transport', async () => {
    const sent: Send[] = [];
    const files = new Files({
      client: {
        send: (request) => {
          sent.push(request);
          return Promise.resolve(request.download === undefined
            ? { kind: 'answer', status: 201, ok: true, body: { id: 41 } }
            : { kind: 'answer', status: 200, ok: true, bytes: new Uint8Array([1, 2]) });
        },
      },
    } as FilesDeps);
    const f = fixture(files);
    const valid = { conversation: 12, filename: '../a b.png', mediaType: 'image/png', data: 'AQI=' };
    expect(await f.ipc.invoke(f.event, 'uploadFile', [valid])).toEqual({ ok: true, value: { kind: 'reply', status: 201, body: { id: 41 } } });
    expect(await f.ipc.invoke(f.event, 'downloadFile', [{ conversation: 12, file: 41 }])).toEqual({ ok: true, value: { kind: 'bytes', data: 'AQI=' } });
    expect(await f.ipc.invoke(f.event, 'uploadFile', [{ ...valid, conversation: '12' }])).toEqual({ ok: false, kind: 'refused' });
    expect(await f.ipc.invoke(f.event, 'uploadFile', [{ ...valid, channel: 'general' }])).toEqual({ ok: false, kind: 'refused' });
    expect(await f.ipc.invoke(f.event, 'downloadFile', [{ conversation: 0, file: 41 }])).toEqual({ ok: false, kind: 'refused' });
    expect(await f.ipc.invoke(f.event, 'downloadFile', [{ conversation: 12, file: 41, path: 'a' }])).toEqual({ ok: false, kind: 'refused' });
    const named = { channel: 'general', channelId: 7, filename: 'a b.png', mediaType: 'image/png', data: 'AQI=' };
    expect((await f.ipc.invoke(f.event, 'uploadFile', [named])).ok).toBe(true);
    expect(sent.pop()).toMatchObject({ op: 'uploadFile', params: { channel: 'general' }, query: 'channel_id=7' });
    for (const channelId of [0, '7', null, undefined]) {
      expect(await f.ipc.invoke(f.event, 'uploadFile', [{ ...named, channelId }])).toEqual({ ok: false, kind: 'refused' });
    }
    expect(await f.ipc.invoke(f.event, 'uploadFile', [{ ...valid, channelId: 7 }])).toEqual({ ok: false, kind: 'refused' });
    expect(sent).toMatchObject([
      { op: 'uploadDmFile', params: { conversation: 12 }, upload: { mediaType: 'image/png', bytes: new Uint8Array([1, 2]), filename: 'a b.png' } },
      { op: 'dmFileBytes', params: { conversation: 12, file: 41 }, download: { maxBytes: MAX_DOWNLOAD_BYTES } },
    ]);
  });

  it('saves a DM attachment natively only after a gesture and under one session', async () => {
    const sent: Send[] = [];
    const written: [string, Uint8Array][] = [];
    const suggestions: string[] = [];
    let refused = false;
    const chosen = join(process.cwd(), 'chosen.png');
    const capture = { generation: 1, token: 'tok', origin: 'https://a.example', signal: new AbortController().signal };
    const files = new Files({
      client: {
        send: (request) => {
          sent.push(request);
          if (refused) return Promise.resolve({ kind: 'answer', status: 403, ok: false });
          return Promise.resolve(request.download === undefined
            ? { kind: 'answer', status: 200, ok: true, body: dmFile }
            : { kind: 'answer', status: 200, ok: true, bytes: new Uint8Array([1, 2]) });
        },
      },
      session: { capture: () => capture, current: (held) => held === capture },
      downloadsDir: () => process.cwd(),
      chooseSavePath: (path) => {
        suggestions.push(path);
        return Promise.resolve(chosen);
      },
      writeFile: (path, bytes) => {
        written.push([path, bytes]);
        return Promise.resolve();
      },
      join,
      isAbsolute,
      log: () => undefined,
    });
    const f = fixture(files);
    const target = { conversation: 12, file: 41 };
    expect(await f.ipc.invoke(f.event, 'saveFile', [target])).toEqual({ ok: false, kind: 'refused' });
    expect(sent).toEqual([]);
    f.input.recent = true;
    expect(await f.ipc.invoke(f.event, 'saveFile', [target])).toEqual({ ok: true, value: 'saved' });
    expect(written).toEqual([[chosen, new Uint8Array([1, 2])]]);
    expect(suggestions).toEqual([join(process.cwd(), dmFile.filename)]);
    expect(sent).toMatchObject([
      { op: 'dmFileMeta', params: target, capture },
      { op: 'dmFileBytes', params: target, capture, download: { maxBytes: MAX_DOWNLOAD_BYTES } },
    ]);
    refused = true;
    expect(await f.ipc.invoke(f.event, 'saveFile', [target])).toEqual({ ok: true, value: 'forbidden' });
    expect(suggestions).toHaveLength(1);
    expect(written).toHaveLength(1);
  });

  it('uploads a well-formed file, parsed into data main shaped', async () => {
    const f = fixture();
    expect((await f.ipc.invoke(f.event, 'uploadFile', [upload()])).ok).toBe(true);
    expect(f.calls).toHaveLength(1);
    expect(f.calls[0]?.[1][0]).toMatchObject({ channel: 'general', filename: 'a.png', mediaType: 'image/png' });
  });

  it('refuses an upload one byte over the cap, before anything runs', async () => {
    const f = fixture();
    const data = Buffer.alloc(MAX_UPLOAD_BYTES + 1).toString('base64');
    expect(await f.ipc.invoke(f.event, 'uploadFile', [upload({ data })])).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });

  it('accepts an upload at the cap', async () => {
    const f = fixture();
    const data = Buffer.alloc(MAX_UPLOAD_BYTES).toString('base64');
    expect((await f.ipc.invoke(f.event, 'uploadFile', [upload({ data })])).ok).toBe(true);
  });

  it.each([
    ['an extra key (a URL, a header, a path)', upload({ url: 'https://evil.example/' })],
    ['a path-like channel', upload({ channel: '../x' })],
    ['bytes as a number array', upload({ data: [1, 2, 3] })],
    ['no arguments', undefined],
  ])('refuses an upload with %s', async (_n, arg) => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event, 'uploadFile', arg === undefined ? [] : [arg])).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
  });

  it('downloads by file number only', async () => {
    const f = fixture();
    expect((await f.ipc.invoke(f.event, 'downloadFile', [5])).ok).toBe(true);
    for (const bad of [0, -1, 1.5, '5', null, { id: 5 }, 2 ** 60]) {
      expect(await f.ipc.invoke(f.event, 'downloadFile', [bad])).toEqual({ ok: false, kind: 'refused' });
    }
    expect(f.calls).toHaveLength(1);
  });

  it('saves only right after the person’s own input, and counts the refusal by reason', async () => {
    const f = fixture();
    expect(await f.ipc.invoke(f.event, 'saveFile', [5])).toEqual({ ok: false, kind: 'refused' });
    expect(f.calls).toEqual([]);
    expect(f.logs).toEqual(['conch-desktop: refused an IPC call (gesture); 1 so far']);
    f.input.recent = true;
    expect(await f.ipc.invoke(f.event, 'saveFile', [5])).toEqual({ ok: true, value: 'cancelled' });
    expect(f.calls).toEqual([['save', [5]]]);
  });

  it('cannot be given a path to save to: any second argument or a string is a bad shape', async () => {
    const f = fixture();
    f.input.recent = true;
    for (const args of [[5, '/home/me/.bashrc'], ['/home/me/.bashrc'], [{ id: 5, path: '/x' }], []]) {
      expect(await f.ipc.invoke(f.event, 'saveFile', args)).toEqual({ ok: false, kind: 'refused' });
    }
    expect(f.calls).toEqual([]);
  });

  it('does not ask for gesture on the shape check: a bad shape is refused as a shape', async () => {
    const f = fixture();
    await f.ipc.invoke(f.event, 'saveFile', ['x']);
    expect(f.logs[0]).toContain('(shape)');
  });
});
