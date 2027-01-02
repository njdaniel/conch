import { StrictMode } from 'react';
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import * as composerModule from './Composer';
import { SPOILER_FILE_PREFIX } from './schema/file';

// See openChat: the bound on the app's first boot, under the 5 s test timeout.
const bootMs = 4000;
const origin = 'http://127.0.0.1:8080';
const secret = 'conch_secret_token_value';
const ticket = 'conch_wst_TICKETTICKETTICKETTICKETTICKETTICKETTICKET';
const at = '2026-10-25T10:00:00Z';
const member = { id: 2, kind: 'human', name: 'ada', role: 'member', voice_allowed: false };
const channels = [{ id: 7, name: 'general', created_at: at }, { id: 8, name: 'ops', created_at: at }];
const NativeURL = URL;
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

function png(): Uint8Array<ArrayBuffer> {
  return Uint8Array.from([
    0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
    0, 0, 0, 13, 0x49, 0x48, 0x44, 0x52,
    0, 0, 0, 1, 0, 0, 0, 1,
    8, 6, 0, 0, 0, 0, 0, 0, 0,
  ]);
}

function image(name: string): File {
  return new File([png()], name, { type: 'image/png' });
}

interface SentMessage {
  body: string;
  audience?: unknown;
  payload?: { schema: string; data: { file_ids: number[] } };
}

interface UploadCall {
  channel: string;
  filename: string;
  query: string;
  mediaType: string | null;
  bytes: Blob;
  signal: AbortSignal;
}

function storedMessage(id: number, request: SentMessage, channel_id = 7) {
  return {
    schema: 'conch.message.v2', id, channel_id, author_id: 2, created_at: at, body: request.body,
    ...(request.audience === undefined ? {} : { audience: request.audience }),
    ...(request.payload === undefined ? {} : { payload: request.payload }),
  };
}

class FakeSocket {
  static all: FakeSocket[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((event: { data: unknown }) => void) | null = null;
  onclose: ((event: { code: number }) => void) | null = null;
  constructor(readonly url: string) { FakeSocket.all.push(this); }
  close() {}
  open() { act(() => { this.onopen?.(); }); }
  drop(code: number) { act(() => { this.onclose?.({ code }); }); }
}

interface Server {
  history: Record<string, ReturnType<typeof storedMessage>[]>;
  uploads: UploadCall[];
  posts: { channel: string; request: SentMessage }[];
  upload: (call: UploadCall) => Response | Promise<Response>;
  post: (channel: string, request: SentMessage) => Response | Promise<Response>;
  whoami: () => Response;
  channels: typeof channels;
  // The channel's members as the server lists them; ada alone by default.
  members: { principal_id: number; created_at: string; name: string; kind: string }[];
  nextFile: number;
  nextMessage: number;
  // Uploads the server dropped, and how it answers a question about a file.
  gone: Set<number>;
  meta: (id: number, answer: () => Response) => Response;
}

let server: Server;

function fileMetadata(call: UploadCall, id: number) {
  return {
    schema: 'conch.file.v1', id, channel_id: 7, uploader_id: 2, filename: call.filename,
    media_type: call.mediaType ?? 'application/octet-stream', size: call.bytes.size,
    sha256: 'a'.repeat(64), created_at: at,
  };
}

function install() {
  server = {
    history: { general: [], ops: [] }, uploads: [], posts: [], channels,
    members: [{ principal_id: 2, created_at: at, name: 'ada', kind: 'human' }],
    nextFile: 70, nextMessage: 100, gone: new Set(), meta: (_id, answer) => answer(),
    upload: (call) => json(fileMetadata(call, server.nextFile++), 201),
    post: (channel, request) => {
      const message = storedMessage(server.nextMessage++, request, channel === 'general' ? 7 : 8);
      server.history[channel]?.push(message);
      return json({ message }, 201);
    },
    whoami: () => json(member),
  };
  vi.stubGlobal('WebSocket', FakeSocket);
  vi.stubGlobal('createImageBitmap', vi.fn(() => Promise.resolve({ width: 1, height: 1, close: vi.fn() })));
  let objectUrl = 1;
  class PreviewURL extends NativeURL {
    static override createObjectURL(): string { return `blob:test-${String(objectUrl++)}`; }
    static override revokeObjectURL(): void {}
  }
  vi.stubGlobal('URL', PreviewURL);
  vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const url = new NativeURL(typeof input === 'string' ? input : input instanceof NativeURL ? input.href : input.url, origin);
    if (new Headers(init?.headers).get('Authorization') !== `Bearer ${secret}`) return Promise.resolve(json({}, 401));
    const path = url.pathname;
    if (path === '/v1/whoami') return Promise.resolve(server.whoami());
    if (path === '/v1/channels') return Promise.resolve(json({ channels: server.channels }));
    if (path === '/v1/ws-tickets') return Promise.resolve(json({ ticket, expires_at: at }, 201));
    const file = /^\/v2\/files\/(\d+)(\/meta)?$/.exec(path);
    if (file !== null) {
      const id = Number(file[1]);
      const call = server.gone.has(id) ? undefined : server.uploads[id - 70];
      const found = () => call === undefined ? json({ code: 'file_not_found', message: 'file not found' }, 404) : json(fileMetadata(call, id));
      if (call === undefined || file[2] !== undefined) return Promise.resolve(server.meta(id, found));
      return Promise.resolve(new Response(call.bytes, { status: 200, headers: { 'Content-Type': 'application/octet-stream' } }));
    }
    const route = /^\/v[12]\/channels\/([^/]+)\/(members|nets|messages|files)$/.exec(path);
    if (route?.[1] === undefined) return Promise.resolve(json({}, 404));
    const channel = decodeURIComponent(route[1]);
    if (route[2] === 'members') return Promise.resolve(json({ members: server.members }));
    if (route[2] === 'nets') return Promise.resolve(json({ nets: [{ id: 5, channel_id: 7, name: 'alpha', members: [{ principal_id: 2, role: 'member' }], created_at: at }] }));
    if (route[2] === 'files') {
      const call: UploadCall = {
        channel,
        // The name travels in a header, never the query string (#2292).
        filename: decodeURIComponent(new Headers(init?.headers).get('X-Conch-Filename') ?? ''),
        query: url.search,
        mediaType: new Headers(init?.headers).get('Content-Type'),
        bytes: init?.body as Blob,
        signal: init?.signal as AbortSignal,
      };
      server.uploads.push(call);
      return Promise.resolve(server.upload(call));
    }
    if (init?.method === 'POST') {
      const request = JSON.parse(init.body as string) as SentMessage;
      server.posts.push({ channel, request });
      return Promise.resolve(server.post(channel, request));
    }
    const order = url.searchParams.get('order') ?? 'asc';
    const limit = Number(url.searchParams.get('limit') ?? '100');
    if (order === 'asc') {
      const after = Number(url.searchParams.get('after') ?? '0');
      const visible = (server.history[channel] ?? []).filter((message) => message.id > after);
      const page = visible.slice(0, limit);
      return Promise.resolve(json({ messages: page, ...(page.length === limit ? { next_after: page.at(-1)?.id ?? after } : {}) }));
    }
    const before = url.searchParams.get('before');
    const visible = (server.history[channel] ?? []).filter((message) => before === null || message.id < Number(before));
    return Promise.resolve(json({ messages: visible.slice(-limit).reverse() }));
  }));
}

async function openChat(onRender?: (view: ReturnType<typeof render>) => void, strictMode = false) {
  window.localStorage.setItem('conch.web.token', secret);
  window.location.hash = '';
  const view = render(strictMode ? <StrictMode><App origin={origin} /></StrictMode> : <App origin={origin} />);
  onRender?.(view);
  // By label, not role: a role query walks the whole page's accessibility
  // tree on every poll, and under a loaded machine that polling competes with
  // the render it waits for (issue #1780).
  // The wait is the app's first boot: whoami, channels and history, each a
  // real fetch Response whose body resolves on macrotasks that neither fake
  // timers nor a flushed microtask queue can order. Its bound is therefore a
  // hang detector, not a measure: just under the 5 s test timeout, so a real
  // hang still names the missing element instead of timing the test out.
  const log = await screen.findByLabelText('Messages', undefined, { timeout: bootMs });
  expect(log.getAttribute('role')).toBe('log');
  await waitFor(() => { expect(FakeSocket.all.length).toBeGreaterThan(0); }, { timeout: bootMs });
  const socket = FakeSocket.all.at(-1) as FakeSocket;
  socket.open();
  await waitFor(() => { expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').disabled).toBe(false); }, { timeout: bootMs });
  return socket;
}

// The net cannot be chosen before the list of nets has arrived: a change to an
// option the To: list does not have yet is lost (issue #3595).
async function netOffered() {
  await screen.findByText('net alpha', { selector: 'option' });
}

function choose(...files: File[]) {
  fireEvent.change(screen.getByLabelText('Choose files'), { target: { files } });
}

function clickSend() {
  // The button's label, then its enclosing button, which is clicked: no role
  // query (issue #1780).
  const button = screen.getByText('Send').closest('button');
  expect(button).not.toBeNull();
  fireEvent.click(button as HTMLButtonElement);
}

beforeEach(() => {
  window.sessionStorage.clear();
  window.localStorage.clear();
  FakeSocket.all = [];
  install();
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('Composer and App attachment sending', () => {
  it('keeps the attachment context unchanged while typing, and renews it when files change', async () => {
    const values: composerModule.ComposerAttachmentContextValue[] = [];
    const original = composerModule.ComposerAttachmentProvider;
    const provider = vi.spyOn(composerModule, 'ComposerAttachmentProvider').mockImplementation((props) => {
      values.push(props.value);
      return original(props);
    });
    const current = () => {
      const value = values.at(-1);
      if (value === undefined) throw new Error('The attachment provider did not render');
      return value;
    };
    try {
      await openChat();
      const before = current();
      fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: 'a' } });
      const typed = current();
      expect(typed).toBe(before);

      act(() => {
        typed.add([{ filename: 'new.png', mediaType: 'image/png', bytes: new Blob(['new']) }]);
      });
      const added = current();
      expect(added).not.toBe(typed);
      const attachment = added.attachments[0];
      if (attachment === undefined) throw new Error('The attachment was not added');
      act(() => {
        added.remove(attachment.clientId);
      });
      expect(current()).not.toBe(added);
      expect(current().attachments).toHaveLength(0);
    } finally {
      provider.mockRestore();
    }
  });

  // Every key handler of the page together, those of the lobby (help, F6)
  // included: the search goes through all loaded messages.
  it('searches the page for no dialog when a letter is typed, and does for a shortcut', async () => {
    await openChat();
    const composer = screen.getByLabelText('Message #general');
    const searches = vi.spyOn(document, 'querySelectorAll');
    const forDialogs = () => searches.mock.calls.filter(([selector]) => selector.includes('dialog')).length;
    try {
      fireEvent.keyDown(composer, { key: 'a' });
      expect(forDialogs()).toBe(0);
      for (const shortcut of [{ key: 'F6' }, { key: '/', ctrlKey: true }]) {
        const before = forDialogs();
        fireEvent.keyDown(composer, shortcut);
        expect(forDialogs()).toBeGreaterThan(before);
      }
    } finally {
      searches.mockRestore();
    }
  });

  it('uploads only on Send and posts an image-only filename fallback with its payload', async () => {
    await openChat();
    choose(image('shot.png'));
    await screen.findByText('shot.png');
    expect(server.uploads).toHaveLength(0);
    expect(server.posts).toHaveLength(0);
    clickSend();
    await screen.findByText('Sent');
    expect(server.uploads).toHaveLength(1);
    expect(server.posts).toHaveLength(1);
    expect(server.posts[0]?.request).toEqual({
      body: 'shot.png',
      payload: { schema: 'conch.file_attachment.v1', data: { file_ids: [70] } },
    });
    expect(server.uploads[0]?.mediaType).toBe('image/png');
  });

  it('shows a successful send under StrictMode', async () => {
    await openChat(undefined, true);
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: 'strict success' } });
    clickSend();
    await screen.findByText('Sent');
    expect(server.posts).toHaveLength(1);
  });

  it('shows a failed send under StrictMode', async () => {
    await openChat(undefined, true);
    server.post = () => json({ code: 'refused' }, 403);
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: 'strict failure' } });
    clickSend();
    await screen.findByText('Failed');
    expect(server.posts).toHaveLength(1);
  });

  it('shows the desktop’s own 413 (desktop_unavailable) as the size line and keeps the file', async () => {
    await openChat();
    server.upload = () => json({ code: 'desktop_unavailable', message: 'The desktop app accepts files up to 20 MiB.' }, 413);
    choose(image('huge.png'));
    await screen.findByText('huge.png');
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: 'kept' } });
    clickSend();
    await screen.findByText('The desktop app accepts files up to 20 MiB.');
    expect(server.posts).toHaveLength(0);
    expect(screen.getByText('huge.png')).toBeTruthy();
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('kept');
  });

  it('preserves caption and ready ids across an upload refusal, then retries only the failed file', async () => {
    await openChat();
    let refuseSecond = true;
    server.upload = (call) => {
      if (call.filename === 'large.png' && refuseSecond) return json({ code: 'file_too_large', message: 'a file may be at most 10485760 bytes' }, 413);
      return json(fileMetadata(call, server.nextFile++), 201);
    };
    choose(image('ready.png'), image('large.png'));
    await screen.findByText('large.png');
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: 'caption kept' } });
    clickSend();
    await screen.findByText('large.png is too large: this server takes files up to 10 MB.');
    expect(server.posts).toHaveLength(0);
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('caption kept');

    refuseSecond = false;
    fireEvent.click(screen.getByRole('button', { name: 'Retry upload of large.png' }));
    await waitFor(() => { expect(server.uploads).toHaveLength(3); });
    expect(server.posts).toHaveLength(0);
    clickSend();
    await screen.findByText('Sent');
    expect(server.uploads.map((call) => call.filename)).toEqual(['ready.png', 'large.png', 'large.png']);
    expect(server.posts[0]?.request).toEqual({
      body: 'caption kept',
      payload: { schema: 'conch.file_attachment.v1', data: { file_ids: [70, 71] } },
    });
  });

  it.each([
    ['', 0],
    [', with the computer clock set back an hour', -3_600_000],
  ])('holds both Retry and Send until the upload rate limit ends%s', async (_name, shift) => {
    await openChat();
    const accept = server.upload;
    server.upload = () => new Response(JSON.stringify({ code: 'rate_limited', message: 'slow down' }), {
      status: 429, headers: { 'Retry-After': '17' },
    });
    choose(image('later.png'));
    await screen.findByText('later.png');
    const box = screen.getByLabelText<HTMLTextAreaElement>('Message #general');
    fireEvent.change(box, { target: { value: 'caption kept' } });
    vi.useFakeTimers({ toFake: ['Date', 'performance', 'setTimeout', 'clearTimeout'] });
    try {
      clickSend();
      await vi.waitFor(() => { expect(screen.getByRole('alert').textContent).toBe('later.png: Too many uploads. Try again in 17 seconds.'); });
      vi.setSystemTime(Date.now() + shift);
      expect(screen.queryByRole('button', { name: 'Retry upload of later.png' })).toBeNull();
      expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Send' }).disabled).toBe(true);
      expect(box.value).toBe('caption kept');
      expect(screen.getByRole('button', { name: 'Remove later.png' })).toBeDefined();
      expect(server.uploads).toHaveLength(1);

      await act(async () => { await vi.advanceTimersByTimeAsync(17_000); });
      expect(screen.getByRole('alert').textContent).toBe('later.png: Too many uploads. You can try again now.');
      server.upload = accept;
      fireEvent.click(screen.getByRole('button', { name: 'Retry upload of later.png' }));
      expect(server.uploads).toHaveLength(2);
      await act(() => Promise.resolve());
    } finally {
      vi.useRealTimers();
    }
  });

  it('shows honest indeterminate progress, cancels without posting, and retains the draft', async () => {
    await openChat();
    server.upload = (call) => new Promise<Response>((_resolve, reject) => {
      call.signal.addEventListener('abort', () => { reject(new DOMException('cancelled', 'AbortError')); }, { once: true });
    });
    choose(image('cancel.png'));
    await screen.findByText('cancel.png');
    clickSend();
    const progress = await screen.findByRole('progressbar', { name: 'Uploading cancel.png' });
    expect(progress.hasAttribute('value')).toBe(false);
    fireEvent.click(screen.getByRole('button', { name: 'Cancel upload of cancel.png' }));
    await screen.findByText('Upload cancelled.');
    expect(server.posts).toHaveLength(0);
    expect(screen.getByText('cancel.png')).toBeDefined();
    expect(screen.getByRole('button', { name: 'Retry upload of cancel.png' })).toBeDefined();
  });

  it('uploads a marked file under the prefixed name, keeps the mark across an audience switch and a retry, and locks it once uploaded', async () => {
    await openChat();
    let refuse = true;
    server.upload = (call) => {
      if (call.filename === `${SPOILER_FILE_PREFIX}large.png` && refuse) return json({ code: 'file_too_large', message: 'a file may be at most 10485760 bytes' }, 413);
      return json(fileMetadata(call, server.nextFile++), 201);
    };
    choose(image('ready.png'), image('large.png'));
    await screen.findByText('large.png');
    fireEvent.click(screen.getByRole('button', { name: 'Mark large.png as spoiler' }));
    await netOffered();
    fireEvent.change(screen.getByLabelText('To:'), { target: { value: 'net:5' } });
    await screen.findByLabelText('Message net alpha');
    fireEvent.change(screen.getByLabelText('To:'), { target: { value: 'channel' } });
    await screen.findByText('large.png');
    expect(screen.getByRole('button', { name: 'Mark large.png as spoiler' }).getAttribute('aria-pressed')).toBe('true');
    clickSend();
    await screen.findByText('large.png is too large: this server takes files up to 10 MB.');
    // ready.png is uploaded: its mark is disabled, with the reason, not re-uploaded.
    const locked = screen.getByRole('button', { name: 'Mark ready.png as spoiler' });
    expect(locked.hasAttribute('disabled')).toBe(true);
    // ready.png's own reason, by its aria-describedby: large.png may still be
    // sealed for a moment and show the same words, so a page-wide query races.
    const reasonId = locked.getAttribute('aria-describedby');
    expect(reasonId).not.toBeNull();
    expect(document.getElementById(reasonId ?? '')?.textContent).toMatch(/Already uploading or uploaded/);
    // large.png failed: its mark survives, and can still be changed.
    expect(screen.getByRole('button', { name: 'Mark large.png as spoiler' }).getAttribute('aria-pressed')).toBe('true');
    refuse = false;
    fireEvent.click(screen.getByRole('button', { name: 'Retry upload of large.png' }));
    await waitFor(() => { expect(server.uploads).toHaveLength(3); });
    clickSend();
    await screen.findByText('Sent');
    expect(server.uploads.map((call) => call.filename)).toEqual(['ready.png', `${SPOILER_FILE_PREFIX}large.png`, `${SPOILER_FILE_PREFIX}large.png`]);
    expect(server.posts[0]?.request.body).toBe(`ready.png, ${SPOILER_FILE_PREFIX}large.png`);
  });

  it('freezes the spoiler marks of a whole send: a queued file cannot be marked while the first upload is held', async () => {
    await openChat();
    let finish = () => {};
    server.upload = (call) => new Promise<Response>((resolve) => { finish = () => { resolve(json(fileMetadata(call, server.nextFile++), 201)); }; });
    choose(image('first.png'), image('second.png'));
    await screen.findByText('second.png');
    clickSend();
    await waitFor(() => { expect(server.uploads).toHaveLength(1); });
    const queued = screen.getByRole('button', { name: 'Mark second.png as spoiler' });
    expect(queued.hasAttribute('disabled')).toBe(true);
    expect(queued.getAttribute('aria-pressed')).toBe('false');
    expect(screen.getByRole('button', { name: 'Mark first.png as spoiler' }).hasAttribute('disabled')).toBe(true);
    fireEvent.click(queued);
    expect(screen.getByRole('button', { name: 'Mark second.png as spoiler' }).getAttribute('aria-pressed')).toBe('false');
    finish();
    await waitFor(() => { expect(server.uploads).toHaveLength(2); });
    finish();
    await screen.findByText('Sent');
    expect(server.uploads.map((call) => call.filename)).toEqual(['first.png', 'second.png']);
    expect(server.uploads.map((call) => call.query)).toEqual(['?channel_id=7', '?channel_id=7']);
    expect(server.posts[0]?.request.body).toBe('first.png, second.png');
  });

  it('keeps text and image drafts scoped to the channel and normalized audience', async () => {
    await openChat();
    choose(image('private.png'));
    await screen.findByText('private.png');
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: 'general words' } });
    fireEvent.click(screen.getByRole('button', { name: 'ops' }));
    await screen.findByLabelText('Message #ops');
    expect(screen.queryByText('private.png')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'general' }));
    await screen.findByText('private.png');
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('general words');
    await netOffered();
    fireEvent.change(screen.getByLabelText('To:'), { target: { value: 'net:5' } });
    await screen.findByLabelText('Message net alpha');
    expect(screen.queryByText('private.png')).toBeNull();
    fireEvent.change(screen.getByLabelText('To:'), { target: { value: 'channel' } });
    expect(await screen.findByText('private.png')).toBeDefined();
  });

  it('freezes the original audience while uploading even if a target event arrives', async () => {
    await openChat();
    let finish: () => void = () => undefined;
    server.upload = (call) => new Promise<Response>((resolve) => { finish = () => { resolve(json(fileMetadata(call, 70), 201)); }; });
    choose(image('frozen.png'));
    await screen.findByText('frozen.png');
    clickSend();
    await screen.findByRole('progressbar');
    expect(screen.getByLabelText<HTMLSelectElement>('To:').disabled).toBe(true);
    await netOffered();
    fireEvent.change(screen.getByLabelText('To:'), { target: { value: 'net:5' } });
    await act(async () => { finish(); await Promise.resolve(); });
    await screen.findByText('Sent');
    expect(server.posts[0]?.channel).toBe('general');
    expect(server.posts[0]?.request.audience).toBeUndefined();
  });

  it('drops a late upload completion after logout and never posts it', async () => {
    await openChat();
    let finish: () => void = () => undefined;
    server.upload = (call) => new Promise<Response>((resolve) => { finish = () => { resolve(json(fileMetadata(call, 70), 201)); }; });
    choose(image('late.png'));
    await screen.findByText('late.png');
    clickSend();
    await screen.findByRole('progressbar');
    act(() => {
      window.localStorage.removeItem('conch.web.token');
      window.dispatchEvent(new StorageEvent('storage', { key: 'conch.web.token', oldValue: secret, newValue: null, storageArea: window.localStorage }));
    });
    await screen.findByLabelText('Credential');
    await act(async () => { finish(); await Promise.resolve(); });
    expect(server.posts).toHaveLength(0);
    expect(screen.queryByText('late.png')).toBeNull();
  });

  it('drops a late upload completion after channel access loss', async () => {
    const socket = await openChat();
    let finish: () => void = () => undefined;
    server.upload = (call) => new Promise<Response>((resolve) => { finish = () => { resolve(json(fileMetadata(call, 70), 201)); }; });
    choose(image('revoked.png'));
    await screen.findByText('revoked.png');
    clickSend();
    await screen.findByRole('progressbar');
    server.channels = channels.filter((channel) => channel.name !== 'general');
    socket.drop(1008);
    await screen.findByText('You no longer have access to #general');
    await act(async () => { finish(); await Promise.resolve(); });
    expect(server.posts).toHaveLength(0);
    expect(screen.queryByText('revoked.png')).toBeNull();
  });

  it('retains other channels’ attachment drafts when one channel is lost', async () => {
    await openChat();
    choose(image('general.png'));
    await screen.findByText('general.png');
    fireEvent.click(screen.getByRole('button', { name: 'ops' }));
    await screen.findByLabelText('Message #ops');
    const socket = FakeSocket.all.at(-1) as FakeSocket;
    socket.open();
    await waitFor(() => { expect(screen.getByLabelText<HTMLTextAreaElement>('Message #ops').disabled).toBe(false); });
    choose(image('ops.png'));
    await screen.findByText('ops.png');
    server.channels = channels.filter((channel) => channel.name !== 'ops');
    socket.drop(1008);
    await screen.findByText('You no longer have access to #ops');
    fireEvent.click(screen.getByRole('button', { name: 'general' }));
    expect(await screen.findByText('general.png')).toBeDefined();
    expect(screen.queryByText('ops.png')).toBeNull();
  });

  it('drops a late upload completion after a server switch', async () => {
    let view: ReturnType<typeof render> | undefined;
    await openChat((rendered) => { view = rendered; });
    let finish: () => void = () => undefined;
    server.upload = (call) => new Promise<Response>((resolve) => { finish = () => { resolve(json(fileMetadata(call, 70), 201)); }; });
    choose(image('elsewhere.png'));
    await screen.findByText('elsewhere.png');
    clickSend();
    await screen.findByRole('progressbar');
    view?.rerender(<App origin="http://127.0.0.1:9090" />);
    await act(async () => { finish(); await Promise.resolve(); });
    expect(server.posts).toHaveLength(0);
    expect(screen.queryByText('elsewhere.png')).toBeNull();
  });

  it('reconciles an uncertain attachment post instead of posting or uploading twice', async () => {
    await openChat();
    server.post = (_channel, request) => {
      server.history.general?.push(storedMessage(100, request));
      return Promise.reject(new TypeError('answer lost'));
    };
    choose(image('perhaps.png'));
    await screen.findByText('perhaps.png');
    clickSend();
    await screen.findByText(/^Not confirmed/);
    expect(server.posts).toHaveLength(1);
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByText('Sent');
    expect(server.posts).toHaveLength(1);
    expect(server.uploads).toHaveLength(1);
  });

  it('leaves an uncertain post alone when reconciliation fails, then permits an explicit retry', async () => {
    await openChat();
    let failPost = true;
    let failHistory = true;
    server.post = (_channel, request) => {
      if (failPost) return Promise.reject(new TypeError('answer lost'));
      const message = storedMessage(server.nextMessage++, request);
      server.history.general?.push(message);
      return json({ message }, 201);
    };
    const real = globalThis.fetch;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof NativeURL ? input.pathname : input.url;
      if (failHistory && path.includes('/messages') && path.includes('general') && new NativeURL(path, origin).searchParams.get('order') === 'asc') return Promise.resolve(json({}, 500));
      return real(input, init);
    });
    choose(image('retry.png'));
    await screen.findByText('retry.png');
    clickSend();
    await screen.findByText(/^Not confirmed/);
    failPost = false;
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByText(/^Not confirmed/);
    await waitFor(() => { expect(server.posts).toHaveLength(1); });
    failHistory = false;
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByText('Sent');
    expect(server.posts).toHaveLength(2);
    expect(server.uploads).toHaveLength(1);
    expect(server.posts[1]?.request.payload).toEqual(server.posts[0]?.request.payload);
  });

  it('does not repost when reconciliation history is incomplete', async () => {
    await openChat();
    server.post = () => Promise.reject(new TypeError('answer lost'));
    const real = globalThis.fetch;
    let historyCalls = 0;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new NativeURL(typeof input === 'string' ? input : input instanceof NativeURL ? input.href : input.url, origin);
      if (url.pathname === '/v2/channels/general/messages' && url.searchParams.get('order') === 'asc') {
        historyCalls += 1;
        return Promise.resolve(json({ messages: [], next_after: 0 }));
      }
      return real(input, init);
    });
    choose(image('partial.png'));
    await screen.findByText('partial.png');
    clickSend();
    await screen.findByText(/^Not confirmed/);
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await waitFor(() => { expect(historyCalls).toBe(1); });
    await screen.findByText(/^Not confirmed/);
    expect(server.posts).toHaveLength(1);
    expect(server.uploads).toHaveLength(1);
  });

  it('restores a captioned attachment send after session loss and reconciles before reposting', async () => {
    await openChat();
    server.post = () => Promise.reject(new TypeError('answer lost'));
    const real = globalThis.fetch;
    let expireHistory = false;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new NativeURL(typeof input === 'string' ? input : input instanceof NativeURL ? input.href : input.url, origin);
      if (expireHistory && url.pathname === '/v2/channels/general/messages' && url.searchParams.get('order') === 'asc') {
        return Promise.resolve(json({}, 401));
      }
      return real(input, init);
    });
    await netOffered();
    fireEvent.change(screen.getByLabelText('To:'), { target: { value: 'net:5' } });
    await screen.findByLabelText('Message net alpha');
    choose(image('kept.png'));
    await screen.findByText('kept.png');
    fireEvent.change(screen.getByLabelText('Message net alpha'), { target: { value: 'caption kept' } });
    clickSend();
    await screen.findByText(/^Not confirmed/);
    expect(server.posts).toHaveLength(1);

    expireHistory = true;
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByLabelText('Credential');
    expireHistory = false;
    fireEvent.change(screen.getByLabelText('Credential'), { target: { value: secret } });
    fireEvent.click(screen.getByRole('button', { name: 'Use credential' }));
    await screen.findByRole('log', { name: 'Messages' });
    await screen.findByText('caption kept');
    // The nets are read again after signing in, and until they arrive the row
    // says "net #5".
    await waitFor(() => { expect(screen.getByRole('log', { name: 'Messages' }).textContent).toContain('→ net alpha'); });
    expect(screen.getByText(/^Not confirmed/)).toBeDefined();
    expect(server.posts).toHaveLength(1);
    expect(server.uploads).toHaveLength(1);

    server.history.general = [storedMessage(100, server.posts[0]?.request as SentMessage)];
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByText('Sent');
    expect(server.posts).toHaveLength(1);
    expect(server.uploads).toHaveLength(1);
    expect(server.posts[0]?.request).toEqual({
      body: 'caption kept',
      audience: { kind: 'net', net_id: 5 },
      payload: { schema: 'conch.file_attachment.v1', data: { file_ids: [70] } },
    });
  });

  it('restores an initial attachment POST 401 as one pending send, not a text draft', async () => {
    await openChat();
    let expired = true;
    server.post = (_channel, request) => {
      if (expired) return json({}, 401);
      const message = storedMessage(server.nextMessage++, request);
      server.history.general?.push(message);
      return json({ message }, 201);
    };
    choose(image('captioned.png'));
    await screen.findByText('captioned.png');
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: 'caption survives 401' } });
    clickSend();
    await screen.findByLabelText('Credential');
    expired = false;
    fireEvent.change(screen.getByLabelText('Credential'), { target: { value: secret } });
    fireEvent.click(screen.getByRole('button', { name: 'Use credential' }));
    await screen.findByRole('log', { name: 'Messages' });
    await screen.findByText('Failed');
    expect(screen.getByRole('log', { name: 'Messages' }).textContent).toContain('caption survives 401');
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('');
    expect(screen.getAllByRole('button', { name: 'Retry' })).toHaveLength(1);

    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByText('Sent');
    expect(server.uploads).toHaveLength(1);
    expect(server.posts).toHaveLength(2);
    expect(server.posts[1]?.request).toEqual(server.posts[0]?.request);
    expect(server.posts[1]?.request.payload).toEqual({ schema: 'conch.file_attachment.v1', data: { file_ids: [70] } });
  });

  it('preserves an image-only pending send and file id when its retry POST returns 401', async () => {
    await openChat();
    let initial = true;
    let expired = false;
    server.post = (_channel, request) => {
      if (initial) return Promise.reject(new TypeError('answer lost'));
      if (expired) return json({}, 401);
      const message = storedMessage(server.nextMessage++, request);
      server.history.general?.push(message);
      return json({ message }, 201);
    };
    choose(image('only.png'));
    await screen.findByText('only.png');
    clickSend();
    await screen.findByText(/^Not confirmed/);
    initial = false;
    expired = true;
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByLabelText('Credential');
    expired = false;
    fireEvent.change(screen.getByLabelText('Credential'), { target: { value: secret } });
    fireEvent.click(screen.getByRole('button', { name: 'Use credential' }));
    await screen.findByRole('log', { name: 'Messages' });
    await screen.findByText('Failed');
    expect(screen.getByRole('log', { name: 'Messages' }).textContent).toContain('only.png');
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('');

    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByText('Sent');
    expect(server.uploads).toHaveLength(1);
    expect(server.posts).toHaveLength(3);
    expect(server.posts[2]?.request).toEqual({ body: 'only.png', payload: { schema: 'conch.file_attachment.v1', data: { file_ids: [70] } } });
  });
});

// Issue #1066: an image chosen, pasted or dropped for the next whisper makes
// it a newer draft at once, so the answer to the whisper sent before it can
// never end its audience and send the image to the whole channel.
describe('images for a newer whisper while the last is on its way (issue #1066)', () => {
  const toBot = { kind: 'principals', principal_ids: [3] };
  const to = () => screen.getByLabelText<HTMLSelectElement>('To:');
  const ways: [string, (file: File) => void][] = [
    ['chosen', (file) => { choose(file); }],
    ['pasted', (file) => { fireEvent.paste(screen.getByLabelText('Whisper to bot'), { clipboardData: { files: [file] } }); }],
    ['dropped', (file) => { fireEvent.drop(document.querySelector('form.composer') as HTMLFormElement, { dataTransfer: { files: [file], types: ['Files'] } }); }],
  ];
  it.each(ways)('an image %s keeps the whisper it was added to', async (_how, add) => {
    server.members = [
      { principal_id: 2, created_at: at, name: 'ada', kind: 'human' },
      { principal_id: 3, created_at: at, name: 'bot', kind: 'agent' },
    ];
    await openChat();
    await screen.findByRole('option', { name: 'net alpha' });
    fireEvent.change(to(), { target: { value: 'whisper' } });
    fireEvent.click(await screen.findByRole('checkbox', { name: 'bot [agent]' }));
    fireEvent.change(screen.getByLabelText('Whisper to bot'), { target: { value: 'a' } });
    let answer: (response: Response) => void = () => undefined;
    const accept = server.post;
    server.post = () =>
      new Promise<Response>((resolve) => {
        answer = resolve;
      });
    clickSend();
    await waitFor(() => { expect(server.posts).toHaveLength(1); });
    // Nothing typed: only an image for the next whisper.
    add(image('next.png'));
    await screen.findByText('next.png');
    await act(async () => {
      answer(json({ message: storedMessage(server.nextMessage++, { body: 'a', audience: { kind: 'principals', principal_ids: [2, 3] } }) }, 201));
      await Promise.resolve();
    });
    await screen.findByText('Sent');
    expect(to().value).toBe('whisper');
    expect(screen.getByText('next.png')).toBeDefined();
    server.post = accept;
    clickSend();
    await waitFor(() => { expect(server.posts).toHaveLength(2); });
    expect(server.posts[1]?.request).toEqual({ body: 'next.png', audience: toBot, payload: { schema: 'conch.file_attachment.v1', data: { file_ids: [70] } } });
  });
});

// Issue #1067: images kept across a sign-in that ended by itself follow the
// channel's id and the audience they were added for, as kept text does
// (issue #1039): never to a channel that only has the old name, never to a
// wider audience than the draft's.
describe('images kept across a sign-in that ended (issue #1067)', () => {
  const bot = { principal_id: 3, created_at: at, name: 'bot', kind: 'agent' };
  const ada = { principal_id: 2, created_at: at, name: 'ada', kind: 'human' };
  const to = () => screen.getByLabelText<HTMLSelectElement>('To:');
  const admitted = new WeakSet<FakeSocket>();

  async function letIn() {
    await waitFor(() => {
      for (const socket of FakeSocket.all) {
        if (admitted.has(socket)) continue;
        admitted.add(socket);
        socket.open();
      }
      expect(document.querySelector<HTMLTextAreaElement>('textarea')?.disabled).toBe(false);
    });
  }

  // The credential stops working when ops is opened; the person signs back in
  // with the same one. meanwhile runs while they are signed out; netsHeld,
  // when given, holds every nets answer after that until it resolves.
  async function expireThenSignIn(meanwhile: () => void = () => {}, netsHeld?: Promise<void>) {
    const real = globalThis.fetch;
    let expired = true;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new NativeURL(typeof input === 'string' ? input : input instanceof NativeURL ? input.href : input.url, origin);
      if (expired && url.pathname === '/v2/channels/ops/messages') return Promise.resolve(json({}, 401));
      if (!expired && netsHeld !== undefined && /\/nets$/.test(url.pathname)) return netsHeld.then(() => real(input, init));
      return real(input, init);
    });
    fireEvent.click(screen.getByRole('button', { name: 'ops' }));
    await screen.findByLabelText('Credential');
    expired = false;
    meanwhile();
    FakeSocket.all = [];
    fireEvent.change(screen.getByLabelText('Credential'), { target: { value: secret } });
    fireEvent.click(screen.getByRole('button', { name: 'Use credential' }));
    await screen.findByRole('log', { name: 'Messages' });
  }

  async function openChannel(name: string) {
    fireEvent.click(await screen.findByRole('button', { name }));
    await letIn();
  }

  async function whisperToBot(withNet = false) {
    server.members = [ada, bot];
    await openChat();
    await screen.findByRole('option', { name: 'net alpha' });
    if (withNet) fireEvent.change(to(), { target: { value: 'net:5' } });
    fireEvent.change(to(), { target: { value: 'whisper' } });
    fireEvent.click(await screen.findByRole('checkbox', { name: 'bot [agent]' }));
    choose(image('secret.png'));
    await screen.findByText('secret.png');
  }

  it('an image kept for channel 7 is offered only there after a rename and a new channel of the old name', async () => {
    await openChat();
    choose(image('kept.png'));
    await screen.findByText('kept.png');
    await expireThenSignIn(() => {
      server.channels = [
        { id: 9, name: 'general', created_at: at },
        { id: 7, name: 'original', created_at: at },
        { id: 8, name: 'ops', created_at: at },
      ];
      server.history.original = [];
    });
    await openChannel('general');
    expect(screen.queryByText('kept.png')).toBeNull();
    await openChannel('original');
    await screen.findByText('kept.png');
    clickSend();
    await waitFor(() => { expect(server.posts).toHaveLength(1); });
    expect(server.uploads.map((u) => u.channel)).toEqual(['original']);
    expect(server.posts.map((p) => p.channel)).toEqual(['original']);
  });

  it('an image kept for a channel that is gone is dropped', async () => {
    await openChat();
    choose(image('gone.png'));
    await screen.findByText('gone.png');
    await expireThenSignIn(() => {
      server.channels = [{ id: 8, name: 'ops', created_at: at }, { id: 9, name: 'general', created_at: at }];
    });
    await openChannel('general');
    expect(screen.queryByText('gone.png')).toBeNull();
    expect(document.body.textContent).not.toContain('gone.png');
  });

  it('an image kept from a whisper draft comes back held, then goes to the same people and never to the channel', async () => {
    await whisperToBot();
    let release = () => {};
    const held = new Promise<void>((resolve) => {
      release = resolve;
    });
    await expireThenSignIn(() => {}, held);
    await openChannel('general');
    await screen.findByText(/Checking who this draft goes to/);
    expect(screen.queryByText('secret.png')).toBeNull();
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Send' }).disabled).toBe(true);
    await act(async () => {
      release();
      await Promise.resolve();
    });
    await screen.findByText('secret.png');
    await waitFor(() => {
      expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Send' }).disabled).toBe(false);
    });
    clickSend();
    await screen.findByText('Sent');
    expect(server.posts).toHaveLength(1);
    expect(server.posts[0]?.request.audience).toEqual({ kind: 'principals', principal_ids: [3] });
    expect(server.posts[0]?.request.payload).toEqual({ schema: 'conch.file_attachment.v1', data: { file_ids: [70] } });
  });

  it('an image kept from a whisper whose recipient is gone stays unsendable, and the channel never gets it', async () => {
    await whisperToBot();
    await expireThenSignIn(() => {
      server.members = [ada];
    });
    await openChannel('general');
    await screen.findByText(/no longer available/);
    expect(screen.queryByText('secret.png')).toBeNull();
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Send' }).disabled).toBe(true);
    fireEvent.change(to(), { target: { value: 'channel' } });
    expect(screen.queryByText('secret.png')).toBeNull();
    expect(server.uploads).toHaveLength(0);
    expect(server.posts).toHaveLength(0);
  });

  it('an image kept under a whisper that sits on a net keeps the net under it', async () => {
    await whisperToBot(true);
    await expireThenSignIn();
    await openChannel('general');
    await screen.findByText('secret.png');
    expect(JSON.parse(window.sessionStorage.getItem('conch.web.drafts') ?? '{}')).toMatchObject({
      targets: { '7': { net: 5, whisper: [3], protected: true } },
    });
    clickSend();
    await screen.findByText('Sent');
    expect(server.posts[0]?.request.audience).toEqual({ kind: 'principals', principal_ids: [3] });
  });
});

// Issue #3943: the server drops an upload that no message carries after a day,
// and refuses the message that names it with the words it has for one whose
// files a stored message carries already.
describe('a message whose uploads the server refuses (issue #3943)', () => {
  const caption = 'These are my notes.';
  const refused = () => json({ code: 'invalid_file_attachment', message: 'every attached file must be one you uploaded to this channel and have not yet attached' }, 400);
  const row = () => screen.getByText(caption).closest('li') as HTMLLIElement;
  const retry = () => within(row()).queryByRole('button', { name: 'Retry' });
  // As conchd does: a post is stored if it has every file it names.
  const postAsServer = (channel: string, request: SentMessage) => {
    const ids = request.payload?.data.file_ids ?? [];
    const used = (server.history[channel] ?? []).flatMap((message) => message.payload?.data.file_ids ?? []);
    if (ids.some((id) => server.gone.has(id) || used.includes(id))) return refused();
    const message = storedMessage(server.nextMessage++, request);
    server.history[channel]?.push(message);
    return json({ message }, 201);
  };

  async function sendFiles(...names: string[]) {
    await openChat();
    server.post = (channel, request) => { for (const id of expiring) server.gone.add(id); return postAsServer(channel, request); };
    choose(...names.map(image));
    await screen.findByText(names.at(-1) as string);
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: caption } });
    clickSend();
    await waitFor(() => { expect(server.posts).toHaveLength(1); });
  }
  let expiring: number[] = [];
  beforeEach(() => { expiring = [70]; });

  it('says which file is gone once the channel was read, and Retry uploads it again and sends', async () => {
    await sendFiles('notes.png');
    await screen.findByText('Not sent: notes.png is no longer on the server. Retry uploads it again.');
    expect(screen.queryByText(/every attached file must be/)).toBeNull();
    expect(server.uploads).toHaveLength(1);
    fireEvent.click(retry() as HTMLButtonElement);
    await screen.findByText('Sent');
    expect(server.uploads.map((call) => call.filename)).toEqual(['notes.png', 'notes.png']);
    expect(server.posts.map((post) => post.request)).toEqual([70, 71].map((id) => (
      { body: caption, payload: { schema: 'conch.file_attachment.v1', data: { file_ids: [id] } } })));
    expect(server.history.general?.filter((message) => message.body === caption)).toHaveLength(1);
  });

  it('uploads only the files that are gone, in their place, and keeps each new one when a later upload fails', async () => {
    expiring = [70, 72];
    await sendFiles('one.png', 'two.png', 'three.png');
    await screen.findByText('Not sent: one.png and three.png are no longer on the server. Retry uploads them again.');
    const accept = server.upload;
    server.upload = (call) => call.filename === 'three.png' ? json({ code: 'file_too_large', message: 'the limit is 5 bytes' }, 413) : accept(call);
    fireEvent.click(retry() as HTMLButtonElement);
    await screen.findByText('Not sent: three.png is no longer on the server. Retry uploads it again.');
    expect(screen.getByText('three.png is too large: this server takes files up to 5 B.')).toBeDefined();
    expect(server.posts).toHaveLength(1);
    server.upload = accept;
    // The refused upload took no id.
    server.uploads.pop();
    fireEvent.click(retry() as HTMLButtonElement);
    await screen.findByText('Sent');
    expect(server.uploads.map((call) => call.filename)).toEqual(['one.png', 'two.png', 'three.png', 'one.png', 'three.png']);
    expect(server.posts.at(-1)?.request.payload?.data.file_ids).toEqual([73, 71, 74]);
  });

  const edited = (message: ReturnType<typeof storedMessage>) => ({ ...message, body: 'The caption, edited elsewhere.', edited_at: at });
  it.each([['as it was sent', (message: ReturnType<typeof storedMessage>) => message], ['edited since', edited]] as const)(
    'finds the message that used the files, %s, and sends nothing twice', async (_how, now) => {
      await openChat();
      server.post = (_channel, request) => {
        server.history.general?.push(now(storedMessage(100, request)));
        return refused();
      };
      await netOffered();
      fireEvent.change(screen.getByLabelText('To:'), { target: { value: 'net:5' } });
      await screen.findByLabelText('Message net alpha');
      choose(image('notes.png'));
      await screen.findByText('notes.png');
      fireEvent.change(screen.getByLabelText('Message net alpha'), { target: { value: caption } });
      clickSend();
      await screen.findByText('Sent');
      expect(screen.queryByText(/^Not (sent|confirmed)/)).toBeNull();
      expect(server.posts).toHaveLength(1);
      expect(server.uploads).toHaveLength(1);
    });

  const tombstone = { ...storedMessage(100, { body: 'This message was removed by a moderator.' }), removed: true };
  const unsure: [string, () => void][] = [
    ['the channel was not read to its end', () => { ascending = () => json({ messages: [], next_after: 0 }); }],
    ['the channel could not be read', () => { ascending = () => json({}, 500); }],
    ['the server still has the file, so a message may too', () => { server.meta = () => json(fileMetadata(server.uploads[0] as UploadCall, 70)); }],
    ['the server does not say whether it has the file', () => { server.meta = () => json({}, 500); }],
  ];
  let ascending: (() => Response) | null = null;
  it.each(unsure)('stays not confirmed when %s', async (_why, given) => {
    ascending = null;
    const real = globalThis.fetch;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new NativeURL(typeof input === 'string' ? input : input instanceof NativeURL ? input.href : input.url, origin);
      if (ascending !== null && url.pathname === '/v2/channels/general/messages' && url.searchParams.get('order') === 'asc') return Promise.resolve(ascending());
      return real(input, init);
    });
    await openChat();
    server.post = () => { given(); server.gone.add(70); return refused(); };
    choose(image('notes.png'));
    await screen.findByText('notes.png');
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: caption } });
    clickSend();
    await screen.findByText(/^Not confirmed/);
    expect(row().textContent).not.toContain('no longer on the server');
    expect(server.posts).toHaveLength(1);
    expect(server.uploads).toHaveLength(1);
  });

  it('says why it stays not confirmed when a removed message of theirs may be this one, and how to go on', async () => {
    await openChat();
    server.post = () => { server.history.general?.push(tombstone); server.gone.add(70); return refused(); };
    choose(image('notes.png'));
    await screen.findByText('notes.png');
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: caption } });
    clickSend();
    await screen.findByText('Not confirmed: a message of yours was removed here since, and it may have been this one. You can copy the text and use it again.');
    // Every Retry would end the same way.
    expect(retry()).toBeNull();
    expect(server.posts).toHaveLength(1);
  });

  it('says that a file changed on the disk cannot be read, and asks for it again', async () => {
    await sendFiles('notes.png');
    await screen.findByText(/^Not sent: notes\.png/);
    server.upload = () => Promise.reject(new TypeError('Failed to fetch'));
    // The server can't be reached, and the file is fine.
    fireEvent.click(retry() as HTMLButtonElement);
    await screen.findByText('Cannot reach the server. The file is still here; try again.');
    const read = vi.spyOn(Blob.prototype, 'arrayBuffer').mockRejectedValue(new DOMException('changed', 'NotReadableError'));
    try {
      fireEvent.click(retry() as HTMLButtonElement);
      await screen.findByText('notes.png can’t be read any more. It may have been changed or deleted. Choose it again.');
    } finally { read.mockRestore(); }
    expect(screen.queryByText(/Cannot reach the server/)).toBeNull();
    expect(row().textContent).toContain('This tab no longer has notes.png');
    expect(retry()).toBeNull();
    expect(server.posts).toHaveLength(1);
  });

  it('does not promise a Retry that is not there once only managers may post', async () => {
    await sendFiles('notes.png');
    await screen.findByText('Not sent: notes.png is no longer on the server. Retry uploads it again.');
    server.channels = channels.map((channel) => ({ ...channel, posting: 'managers' }));
    server.upload = () => json({ code: 'channel_announcement_only', message: 'managers only' }, 403);
    fireEvent.click(retry() as HTMLButtonElement);
    await screen.findByText('Not sent: notes.png is no longer on the server.');
    expect(retry()).toBeNull();
  });

  // A copied tab has the stored message and not its file. The first tab uploads
  // the file again and sends it, which this one can't know.
  it.each([
    ['had been refused already', true],
    ['is refused here', false],
  ])('a copy of the tab never says that the message was not sent, when it %s', async (_when, refusedBefore) => {
    await openChat();
    if (!refusedBefore) server.post = () => Promise.reject(new TypeError('answer lost'));
    else server.post = () => { server.gone.add(70); return refused(); };
    choose(image('notes.png'));
    await screen.findByText('notes.png');
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: caption } });
    clickSend();
    await screen.findByText(refusedBefore ? /^Not sent: / : /^Not confirmed/);
    cleanup();
    // What the first tab sent, with its new upload.
    server.gone.add(70);
    server.history.general?.push(storedMessage(100, { body: caption, payload: { schema: 'conch.file_attachment.v1', data: { file_ids: [71] } } }));
    server.post = postAsServer;
    await openChat();
    if (!refusedBefore) fireEvent.click(await screen.findByRole('button', { name: 'Retry' }));
    const line = await screen.findByText('This tab no longer has a file of this message, and the server no longer has its upload. If the message is not in the conversation, choose the file again in a new message.');
    expect(line.className).toContain('unconfirmed');
    expect(screen.queryByText(/Not sent/)).toBeNull();
    expect(server.history.general?.filter((message) => message.body === caption)).toHaveLength(1);
  });

  const goOn = 'and the server no longer has its upload. If the message is not in the conversation, choose the file again in a new message.';
  it.each([
    ['named, when the server still had it at the reload', false, 'notes.png'],
    ['not named, when it was gone before', true, 'a file of this message'],
  ] as const)('keeps the text after a reload, with the file to choose again %s', async (_how, goneBefore, file) => {
    await openChat();
    server.post = () => Promise.reject(new TypeError('answer lost'));
    choose(image('notes.png'));
    await screen.findByText('notes.png');
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: caption } });
    clickSend();
    await screen.findByText(/^Not confirmed/);
    if (goneBefore) server.gone.add(70);
    cleanup();
    await openChat();
    await screen.findByText(caption);
    server.gone.add(70);
    server.post = postAsServer;
    fireEvent.click(retry() as HTMLButtonElement);
    await screen.findByText(`This tab no longer has ${file}, ${goOn}`);
    expect(retry()).toBeNull();
    expect(within(row()).getByRole('button', { name: 'Dismiss' })).toBeDefined();
    expect(server.uploads).toHaveLength(1);
    expect(window.sessionStorage.getItem('conch.web.drafts')).not.toContain('notes.png');

    // The line is still there after one more reload, without another try.
    cleanup();
    await openChat();
    await screen.findByText(`This tab no longer has a file of this message, ${goOn}`);
    expect(screen.getByText(caption)).toBeDefined();
    expect(server.posts).toHaveLength(2);
  });
});
