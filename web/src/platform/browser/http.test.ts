// The browser transport must make exactly the requests the client made before
// the platform seam existed: the same address, the same init, key for key.
// These are the arguments that api.ts passed to fetch then, written out.
import { afterEach, describe, expect, it, vi } from 'vitest';
import { AVATAR_MEDIA_TYPE } from '../../schema/principal';
import { call, fileQuery, ifMatchCall, previewCall, queryOf } from '../operations';
import { http } from './http';
import { sockets } from './sockets';

afterEach(() => {
  vi.unstubAllGlobals();
});

function stubFetch() {
  const fetchMock = vi.fn<typeof fetch>(() => Promise.resolve(new Response('{}')));
  vi.stubGlobal('fetch', fetchMock);
  return fetchMock;
}

describe('the browser HTTP transport', () => {
  it('a bearer GET', async () => {
    const fetchMock = stubFetch();
    await http.get(call('listMessages', { channel: 'red team' }, queryOf({ order: 'desc', limit: '50' })), 'tok');
    expect(fetchMock.mock.calls).toEqual([
      [
        '/v2/channels/red%20team/messages?order=desc&limit=50',
        { headers: { Authorization: 'Bearer tok', Accept: 'application/json' }, cache: 'no-store', credentials: 'omit' },
      ],
    ]);
  });

  it('a previewed GET carries the header on that request alone', async () => {
    const fetchMock = stubFetch();
    await http.get(previewCall('listMembers', 7, { channel: 'general' }), 'tok');
    await http.get(call('listMembers', { channel: 'general' }), 'tok');
    expect(fetchMock.mock.calls).toEqual([
      ['/v1/channels/general/members', { headers: { Authorization: 'Bearer tok', Accept: 'application/json', 'Conch-Preview-As': '7' }, cache: 'no-store', credentials: 'omit' }],
      ['/v1/channels/general/members', { headers: { Authorization: 'Bearer tok', Accept: 'application/json' }, cache: 'no-store', credentials: 'omit' }],
    ]);
  });

  it('a bearer write with a JSON body, and without one', async () => {
    const fetchMock = stubFetch();
    await http.send(call('postMessage', { channel: 'general' }), 'tok', { body: { body: 'hi' }, keepalive: false });
    await http.send(call('logout'), 'tok', { keepalive: false });
    expect(fetchMock.mock.calls).toEqual([
      [
        '/v2/channels/general/messages',
        {
          method: 'POST',
          headers: { Authorization: 'Bearer tok', Accept: 'application/json', 'Content-Type': 'application/json' },
          body: '{"body":"hi"}',
          cache: 'no-store',
          credentials: 'omit',
          keepalive: false,
        },
      ],
      [
        '/v1/credentials/current',
        { method: 'DELETE', headers: { Authorization: 'Bearer tok', Accept: 'application/json' }, body: undefined, cache: 'no-store', credentials: 'omit', keepalive: false },
      ],
    ]);
  });

  it('a write that names the document it was made from, and never any other operation (issue #3581)', async () => {
    const fetchMock = stubFetch();
    const tag = `"${'a'.repeat(64)}"`;
    const body = { volumes: [] };
    await http.send(ifMatchCall('putVoicePreferences', tag), 'tok', { body, keepalive: false });
    await http.send(ifMatchCall('putVoicePreferences', undefined), 'tok', { body, keepalive: false });
    const headers = { Authorization: 'Bearer tok', Accept: 'application/json', 'Content-Type': 'application/json' };
    expect(fetchMock.mock.calls.map(([, init]) => init?.headers)).toEqual([{ ...headers, 'If-Match': tag }, headers]);
    expect(() => http.send({ ...call('putNotificationPreferences'), ifMatch: tag }, 'tok', { body, keepalive: false })).toThrow(TypeError);
    expect(() => http.send({ ...call('putVoicePreferences'), ifMatch: 'x' }, 'tok', { body, keepalive: false })).toThrow(TypeError);
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it('a keepalive DELETE, and a write with a signal', async () => {
    const fetchMock = stubFetch();
    const controller = new AbortController();
    await http.send(call('endSession', { id: 4 }), 'tok', { keepalive: true });
    await http.send(call('voiceTransmit', { channel: 'general' }), 'tok', { body: { state: 'on' }, keepalive: false, signal: controller.signal });
    expect(fetchMock.mock.calls[0]).toEqual([
      '/v1/sessions/4',
      { method: 'DELETE', headers: { Authorization: 'Bearer tok', Accept: 'application/json' }, body: undefined, cache: 'no-store', credentials: 'omit', keepalive: true },
    ]);
    expect(fetchMock.mock.calls[1]?.[1]).toEqual({
      method: 'POST',
      headers: { Authorization: 'Bearer tok', Accept: 'application/json', 'Content-Type': 'application/json' },
      body: '{"state":"on"}',
      cache: 'no-store',
      credentials: 'omit',
      keepalive: false,
      signal: controller.signal,
    });
  });

  it('an open POST, an open GET and the health read send no credential', async () => {
    const fetchMock = stubFetch();
    await http.open(call('login'), { name: 'ada', password: 'pw' });
    await http.open(call('joinInfo'));
    await http.health(call('health'));
    expect(fetchMock.mock.calls).toEqual([
      [
        '/v1/login',
        {
          method: 'POST',
          headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
          body: '{"name":"ada","password":"pw"}',
          cache: 'no-store',
          credentials: 'omit',
        },
      ],
      ['/v1/join', { method: 'GET', headers: { Accept: 'application/json' }, cache: 'no-store', credentials: 'omit' }],
      ['/healthz', { headers: { Accept: 'application/json' }, cache: 'no-store', credentials: 'omit' }],
    ]);
  });

  it('refuses redirects on recovery code redemption', async () => {
    const fetchMock = stubFetch();
    const body = { name: 'ada', code: 'recovery-code', password: 'new-password', totp: '123456' };
    await http.open(call('redeemRecoveryCode'), body);
    expect(fetchMock).toHaveBeenCalledExactlyOnceWith('/v1/password/recovery/codes/redeem', {
      method: 'POST',
      headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
      redirect: 'error',
      cache: 'no-store',
      credentials: 'omit',
    });
  });

  it('a file upload, and a file download', async () => {
    const fetchMock = stubFetch();
    const bytes = new Blob(['png']);
    const controller = new AbortController();
    await http.upload(call('uploadFile', { channel: 'red team' }, fileQuery('screen shot.png')), 'tok', 'image/png', bytes, controller.signal);
    await http.upload(call('uploadFile', { channel: 'general' }, fileQuery('x')), 'tok', '', bytes, controller.signal);
    await http.download(call('fileBytes', { id: 9 }), 'tok');
    expect(fetchMock.mock.calls[0]).toEqual([
      '/v2/channels/red%20team/files',
      {
        method: 'POST',
        headers: { Authorization: 'Bearer tok', Accept: 'application/json', 'Content-Type': 'image/png', 'X-Conch-Filename': 'screen%20shot.png' },
        body: bytes,
        cache: 'no-store',
        credentials: 'omit',
        signal: controller.signal,
      },
    ]);
    expect(fetchMock.mock.calls[1]?.[0]).toBe('/v2/channels/general/files');
    expect(fetchMock.mock.calls[1]?.[1]?.headers).toEqual({ Authorization: 'Bearer tok', Accept: 'application/json', 'X-Conch-Filename': 'x' });
    expect(fetchMock.mock.calls[2]).toEqual(['/v2/files/9', { headers: { Authorization: 'Bearer tok' }, cache: 'no-store', credentials: 'omit' }]);
  });

  it('PUTs the raw avatar Blob with its declared type and bearer', async () => {
    const fetchMock = stubFetch();
    const bytes = new Blob([new Uint8Array([137, 80, 78, 71])], { type: AVATAR_MEDIA_TYPE });
    const { signal } = new AbortController();

    await http.upload(call('putAvatar', { id: 9 }), 'tok', AVATAR_MEDIA_TYPE, bytes, signal);

    expect(fetchMock).toHaveBeenCalledExactlyOnceWith('/v1/principals/9/avatar', {
      method: 'PUT',
      headers: { Authorization: 'Bearer tok', Accept: 'application/json', 'Content-Type': AVATAR_MEDIA_TYPE },
      body: bytes,
      cache: 'no-store',
      credentials: 'omit',
      redirect: 'error',
      signal,
    });
    expect(fetchMock.mock.calls[0]?.[1]?.body).toBe(bytes);
  });

  it('downloads a versioned avatar with its bytes and response headers', async () => {
    const fetchMock = stubFetch();
    const version = 'a'.repeat(64);
    const etag = `"${version}"`;
    const bytes = new Uint8Array([137, 80, 78, 71]);
    fetchMock.mockResolvedValueOnce(new Response(bytes, { headers: { 'Content-Type': AVATAR_MEDIA_TYPE, ETag: etag } }));
    const { signal } = new AbortController();

    const response = await http.download(call('avatarBytes', { id: 9 }, queryOf({ v: version })), 'tok', signal);

    expect(fetchMock).toHaveBeenCalledExactlyOnceWith(`/v1/principals/9/avatar?v=${version}`, {
      headers: { Authorization: 'Bearer tok' },
      cache: 'default',
      credentials: 'omit',
      redirect: 'error',
      signal,
    });
    expect(response.headers.get('ETag')).toBe(etag);
    expect(response.headers.get('Content-Type')).toBe(AVATAR_MEDIA_TYPE);
    expect(new Uint8Array(await response.arrayBuffer())).toEqual(bytes);
  });
});

describe('the file name of an upload', () => {
  it.each([
    ['a plain name', 'a.png', 'a.png'],
    ['a space and a non-ASCII letter', 'caf\u00e9 menu.png', 'caf%C3%A9%20menu.png'],
    ['characters of a query string', 'a&b=c?d#e.png', 'a%26b%3Dc%3Fd%23e.png'],
    ['a plus sign', 'a+b.png', 'a%2Bb.png'],
  ])('goes in a header, never in the address: %s', async (_name, name, header) => {
    const fetchMock = stubFetch();
    await http.upload(call('uploadDmFile', { conversation: 12 }, fileQuery(name)), 'tok', 'image/png', new Blob(['x']), new AbortController().signal);
    expect(fetchMock.mock.calls[0]?.[0]).toBe('/v1/dms/12/files');
    expect(fetchMock.mock.calls[0]?.[1]?.headers).toMatchObject({ 'X-Conch-Filename': header });
    expect(decodeURIComponent(header)).toBe(name);
  });

  it('keeps the rest of a query, and leaves a call with no name alone', async () => {
    const fetchMock = stubFetch();
    await http.upload(call('uploadFile', { channel: 'x' }, 'filename=a.png&v=2'), 'tok', '', new Blob(['x']), new AbortController().signal);
    await http.upload(call('uploadFile', { channel: 'x' }), 'tok', '', new Blob(['x']), new AbortController().signal);
    expect(fetchMock.mock.calls[0]?.[0]).toBe('/v2/channels/x/files?v=2');
    expect(fetchMock.mock.calls[1]?.[0]).toBe('/v2/channels/x/files');
    expect(fetchMock.mock.calls[1]?.[1]?.headers).toEqual({ Authorization: 'Bearer tok', Accept: 'application/json' });
  });
});

describe('the browser socket transport', () => {
  it('opens a ticketed WebSocket on the page’s own host, in the page’s scheme', () => {
    const opened: string[] = [];
    class FakeSocket {
      readonly address: string;
      constructor(address: string) {
        this.address = address;
        opened.push(address);
      }
    }
    vi.stubGlobal('WebSocket', FakeSocket);
    sockets.open('messagesSocket', { channel: 'general', after: '5', heartbeat: '1', ticket: 'tk' });
    sockets.open('occupancySocket', { ticket: 'tk' });
    expect(opened).toEqual([`ws://${window.location.host}/v2/ws?channel=general&after=5&heartbeat=1&ticket=tk`, `ws://${window.location.host}/v1/voice/occupancy/ws?ticket=tk`]);
  });
});
