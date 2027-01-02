import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  askForMemberLink,
  claimMemberLink,
  memberLinkRequests,
  changePassword,
  dmRequest,
  dmTransport,
  channelAuthors,
  claimVoiceShare,
  createVoiceViewer,
  removeVoiceViewer,
  closeInvite,
  createMemberLink,
  convertGuest,
  continueAsOperator,
  signInWithCode,
  signInWithPassword,
  endSession,
  endSignIn,
  fetchAvatar,
  fetchFileBytes,
  fileAttachmentPayload,
  forgetStored,
  getFileMeta,
  getVoicePresence,
  hasToken,
  keptShareQuality,
  readShareQuality,
  writeShareQuality,
  writeVoicePreferences,
  heldElsewhere,
  listChannels,
  listInvites,
  listSignIns,
  loadMessagesAfter,
  loadMessagesAscending,
  editMessage,
  loadThread,
  messageRevisions,
  onCredentialReplacing,
  onReauthRequired,
  onSignedOutElsewhere,
  openSocket,
  openVoiceSocket,
  postMessage,
  previewInvite,
  putAvatar,
  reauth,
  readVoicePreferences,
  redeemInvite,
  reportVoiceTransmit,
  reportVoicePresenceState,
  heldPlace,
  restore,
  searchMessages,
  signIn,
  signOut,
  setPassword,
  signOutEverywhere,
  readHideNonVideo,
  readSharePreviewHidden,
  readVoiceMode,
  stopVoiceShare,
  uploadFile,
  whoAmI,
  writeHideNonVideo,
  writeSharePreviewHidden,
  writeVoiceMode,
  createVoiceSession,
  claimVoiceCamera,
  voiceJoinStanding,
  type VoiceJoinStanding,
} from './api';
import * as api from './api';
import type { ChannelTarget } from './channelTarget';
import { privateCallAPI } from './calls/api';
import { PrivateCalls } from './calls/controller';
import { createDmSession, dmApi } from './dm/api';
import { fixture, later, ownMessage } from './dm/testkit';
import type { PrivateCallResponseV1, PrivateCallSnapshotV1 } from './schema/generated';
import { dmSnapshotV1 } from './schema/generated';
import { AVATAR_MEDIA_TYPE } from './schema/principal';
import { firstDelay, silenceTimeout } from './state/feed';

afterEach(async () => {
  vi.unstubAllGlobals();
  window.sessionStorage.clear();
  window.localStorage.clear();
  // With nothing stored, the next call finds the credential gone and forgets
  // it, so no test starts signed in as the last one ended.
  await listChannels();
});

const key = 'conch.web.token';
const revokedClose = 'credential no longer valid';
const memberToken = 'conch_member_secret';
const otherMemberToken = 'conch_other_member_secret';
const operatorToken = 'conch_operator_secret';
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
const member = { id: 2, kind: 'human', name: 'ada', role: 'member' };
const otherMember = { id: 3, kind: 'human', name: 'bea', role: 'member' };
const operator = { id: 1, kind: 'human', name: 'nick', role: 'operator' };

interface Call {
  readonly path: string;
  readonly method: string;
  readonly auth: string | null;
}

// serve stands in for conchd. answer gets each request and returns its
// response; every call is recorded.
function serve(answer: (call: Call) => Response | Promise<Response>): Call[] {
  const calls: Call[] = [];
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
      const call = { path, method: init?.method ?? 'GET', auth: new Headers(init?.headers).get('Authorization') };
      calls.push(call);
      return Promise.resolve(answer(call));
    }),
  );
  return calls;
}

const whoami = (call: Call) =>
  call.auth === `Bearer ${memberToken}`
    ? json(member)
    : call.auth === `Bearer ${otherMemberToken}`
      ? json(otherMember)
      : call.auth === `Bearer ${operatorToken}`
        ? json(operator)
        : json({}, 401);

// signedInFrom stores token where an earlier load would have, and signs in
// with it as the page does on load.
async function signedInFrom(storage: Storage, token: string): Promise<void> {
  storage.setItem(key, token);
  serve(whoami);
  const result = await restore();
  expect(result.ok).toBe(true);
}

describe('block list reads', () => {
  it('keeps the status and Retry-After from a refusal with no Conch body', async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => new Response('Try again later', { status: 429, headers: { 'Retry-After': '2' } }));
    expect(await api.listBlocks()).toEqual({ ok: false, failure: 'invalid', status: 429, retryAfter: 2 });
  });

  it('recognizes a new sign-in even before a storage event', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const sameSignIn = api.guardSignIn();
    expect(sameSignIn()).toBe(true);
    window.localStorage.setItem(key, otherMemberToken);
    expect(sameSignIn()).toBe(false);
    await signedInFrom(window.localStorage, otherMemberToken);
    expect(sameSignIn()).toBe(false);
    expect(api.guardSignIn()()).toBe(true);
  });
});

describe('DM session access', () => {
  it('keeps a successful in-flight send after a separate request loses access', async () => {
    await signedInFrom(window.sessionStorage, otherMemberToken);
    const session = createDmSession();
    const message = { ...ownMessage(), client_nonce: 'q7Zr0dXv3mJ8wq1P5kLc2A' };
    const reply = later<Response>();
    const requested = later<true>();
    const calls = serve(({ method, path }) => {
      if (method === 'POST' && path === '/v1/dms/12/messages') {
        requested.resolve(true);
        return reply.promise;
      }
      return json({ code: 'own_sign_in_required', message: 'Refused' }, 403);
    });

    const send = () => session.api.send(12, {
      body: message.body,
      client_nonce: message.client_nonce,
      file_ids: message.file_ids ?? [],
    });
    const pending = send();
    await requested.promise;
    expect(await session.api.snapshot()).toMatchObject({ ok: false, failure: 'own_sign_in_required' });
    expect(session.refusal()).toBe('own_sign_in_required');

    reply.resolve(json({ message }, 201));
    expect(await pending).toEqual({ ok: true, message });
    expect(await send()).toEqual({ ok: false, failure: 'own_sign_in_required' });
    expect(calls.map(({ method, path }) => `${method} ${path}`)).toEqual(['POST /v1/dms/12/messages', 'GET /v1/dms/snapshot']);
  });
});

describe('DM file authorization', () => {
  it.each([
    ['upload', () => dmApi.uploadFile(12, 'draft.png', 'image/png', new Blob(['x']), new AbortController().signal)],
    ['download', () => dmApi.fileBytes(12, 41)],
  ] as const)('signs out when a DM %s gets a 401', async (_name, fileRequest) => {
    await signedInFrom(window.sessionStorage, memberToken);
    serve(() => json({}, 401));
    expect(await fileRequest()).toEqual({ ok: false, failure: 'unauthorized' });
    expect(hasToken()).toBe(false);
  });
});

describe.each(['headers', 'success body', 'refusal body'])('DM deadline for stalled %s', (stall) => {
  it.each([
    ['snapshot', dmApi.snapshot],
    ['inbox list', () => dmApi.list('open')],
    ['conversation details', () => dmApi.get(12)],
    ['history', () => dmApi.history(12, { order: 'desc' })],
    ['changes', () => dmApi.changes(12, 6)],
    ['read mark', () => dmApi.markRead(12, 4310)],
    ['open', () => dmApi.open(5)],
    ['hide', () => dmApi.setState(12, 'hidden')],
    ['send', () => dmApi.send(12, { body: 'Hello', client_nonce: 'nonce' })],
    ['edit', () => dmApi.edit(12, 4310, 'Edited')],
    ['remove', () => dmApi.remove(12, 4310)],
    ['search', () => dmApi.search(12, 'Hello')],
    ['file metadata', () => dmApi.fileMeta(12, 41)],
    ['file upload', () => dmApi.uploadFile(12, 'draft.png', 'image/png', new Blob(['x']), new AbortController().signal)],
    ['file download', () => dmApi.fileBytes(12, 41)],
    ['set preferences', () => dmApi.setPreferences('everyone')],
  ] as const)('releases %s at the shared deadline', async (name, request) => {
    await signedInFrom(window.sessionStorage, memberToken);
    const status = stall === 'refusal body' ? 403 : name === 'remove' ? 204 : 200;
    const body = status === 204 ? new Response(null, { status }) : new Response(new ReadableStream(), { status });
    // Chromium can leave a 204 body to drain even though it contains no data.
    if (status === 204) vi.spyOn(body, 'arrayBuffer').mockImplementation(() => new Promise(() => undefined));
    const response = stall === 'headers'
      ? new Promise<Response>(() => undefined)
      : Promise.resolve(body);
    const fetch = vi.fn<typeof globalThis.fetch>(() => response);
    vi.stubGlobal('fetch', fetch);
    vi.useFakeTimers();
    try {
      const done = vi.fn();
      void request().then(done);
      await vi.advanceTimersByTimeAsync(9_999);
      expect(fetch).toHaveBeenCalledTimes(1);
      expect(done).not.toHaveBeenCalled();
      await vi.advanceTimersByTimeAsync(1);
      expect(done).toHaveBeenCalledExactlyOnceWith({ ok: false, failure: name === 'send' ? 'unconfirmed' : 'network' });
      expect(fetch.mock.calls[0]?.[1]?.signal?.aborted).toBe(true);
    } finally {
      vi.useRealTimers();
    }
  });
});

describe.each(['headers', 'success body', 'refusal body'])('private call deadline for stalled %s', (stall) => {
  it.each(['invite', 'history'] as const)('releases %s and aborts its transport at the deadline', async (operation) => {
    await signedInFrom(window.sessionStorage, memberToken);
    const response = stall === 'headers'
      ? new Promise<Response>(() => undefined)
      : Promise.resolve(new Response(new ReadableStream(), { status: stall === 'refusal body' ? 403 : 200 }));
    const fetch = vi.fn<typeof globalThis.fetch>(() => response);
    vi.stubGlobal('fetch', fetch);
    vi.useFakeTimers();
    const scope = { origin: 'https://conch.example.test', account: member.id };
    const frame = fixture<PrivateCallSnapshotV1>('private-call-snapshot-v1-idle');
    const calls = new PrivateCalls(scope, {
      ...privateCallAPI,
      subscribe: (_scope, receive) => {
        receive({ scope, connection: 1, connecting: true });
        receive({ scope, connection: 1, frame });
      },
    }, undefined, () => undefined);
    const stop = calls.start();
    try {
      const done = vi.fn();
      const request = operation === 'invite' ? calls.invite(12) : calls.loadHistory(12);
      void request.then(done);
      await vi.advanceTimersByTimeAsync(9_999);
      expect(fetch).toHaveBeenCalledOnce();
      expect(done).not.toHaveBeenCalled();
      if (operation === 'invite') expect(calls.snapshot().pending.has(12)).toBe(true);
      await vi.advanceTimersByTimeAsync(1);
      expect(done).toHaveBeenCalledOnce();
      expect(fetch.mock.calls[0]?.[1]?.signal?.aborted).toBe(true);
      if (operation === 'invite') {
        expect(calls.snapshot().pending.has(12)).toBe(false);
        expect(calls.snapshot().problems.get(12)).toBe('Could not complete the call action. Try again.');
      }
    } finally {
      stop();
      vi.useRealTimers();
    }
  });
});

it('recovers a silent person socket with a replacement call snapshot', async () => {
  await signedInFrom(window.sessionStorage, memberToken);
  const fetch = vi.fn<typeof globalThis.fetch>((path) => {
    expect(path).toBe('/v1/ws-tickets');
    return Promise.resolve(json({ ticket: 'conch_wst_T', expires_at: '2026-10-14T10:00:00Z' }, 201));
  });
  vi.stubGlobal('fetch', fetch);
  const sockets: Socket[] = [];
  class Socket {
    onopen?: () => void;
    onmessage?: (event: { data: string }) => void;
    close = vi.fn();
    constructor() { sockets.push(this); }
  }
  vi.stubGlobal('WebSocket', Socket);
  vi.useFakeTimers();
  const binding = new AbortController();
  const receive = vi.fn();
  const scope = { origin: 'https://conch.example.test', account: member.id };
  const frame = fixture<PrivateCallSnapshotV1>('private-call-snapshot-v1-idle');
  try {
    privateCallAPI.subscribe(scope, receive, binding.signal);
    await vi.advanceTimersByTimeAsync(0);
    const first = sockets[0];
    first?.onopen?.();
    const stale = first?.onmessage;
    stale?.({ data: JSON.stringify(frame) });
    expect(receive).toHaveBeenLastCalledWith({ scope, connection: 1, frame });

    await vi.advanceTimersByTimeAsync(silenceTimeout - 1);
    expect(first?.close).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1);
    expect(first?.close).toHaveBeenCalledOnce();
    expect(receive).toHaveBeenLastCalledWith({ scope, connection: 1, disconnected: true });
    await vi.advanceTimersByTimeAsync(firstDelay);
    expect(sockets).toHaveLength(2);
    expect(receive).toHaveBeenLastCalledWith({ scope, connection: 2, connecting: true });
    stale?.({ data: JSON.stringify(frame) });
    expect(receive).toHaveBeenLastCalledWith({ scope, connection: 2, connecting: true });
    sockets[1]?.onmessage?.({ data: JSON.stringify(frame) });
    expect(receive).toHaveBeenLastCalledWith({ scope, connection: 2, frame });
    expect(fetch).toHaveBeenCalledTimes(2);
  } finally {
    binding.abort();
    vi.useRealTimers();
  }
});

it.each([
  { view: 'a live call', delays: [1000, 2000, 3000, 3000], live: true },
  { view: 'an idle snapshot', delays: [1000, 2000, 4000, 8000], live: false },
])('uses the expected reconnect delays while holding $view', async ({ delays, live }) => {
  await signedInFrom(window.sessionStorage, memberToken);
  vi.stubGlobal('fetch', () => Promise.resolve(json({ ticket: 'conch_wst_T', expires_at: '2026-10-14T10:00:00Z' }, 201)));
  const sockets: Socket[] = [];
  class Socket {
    onopen?: () => void;
    onmessage?: (event: { data: string }) => void;
    onclose?: (event: { code: number }) => void;
    close() {}
    constructor() { sockets.push(this); }
  }
  vi.stubGlobal('WebSocket', Socket);
  vi.useFakeTimers();
  const idle = fixture<PrivateCallSnapshotV1>('private-call-snapshot-v1-idle');
  const { call } = fixture<PrivateCallResponseV1>('private-call-response-v1');
  const scope = { origin: 'https://conch.example.test', account: call.caller_id };
  const calls = new PrivateCalls(scope, privateCallAPI, undefined, () => undefined);
  const stop = calls.start();
  try {
    await vi.advanceTimersByTimeAsync(0);
    sockets[0]?.onopen?.();
    sockets[0]?.onmessage?.({ data: JSON.stringify(live ? { ...idle, call } : idle) });
    expect(calls.snapshot().current).toEqual(live ? call : null);
    await vi.advanceTimersByTimeAsync(silenceTimeout);
    expect(calls.snapshot().reconnecting).toBe(true);
    for (const [index, delay] of delays.entries()) {
      if (index !== 0) sockets[index]?.onclose?.({ code: 1006 });
      await vi.advanceTimersByTimeAsync(delay - 1);
      expect(sockets).toHaveLength(index + 1);
      await vi.advanceTimersByTimeAsync(1);
      expect(sockets).toHaveLength(index + 2);
    }
    expect(calls.snapshot().current).toEqual(live ? call : null);
  } finally {
    stop();
    vi.useRealTimers();
  }
});

describe('openSocket', () => {
  it('answers a plain network failure, carrying nothing of the error, when the WebSocket constructor throws', async () => {
    await signedInFrom(window.sessionStorage, operatorToken);
    vi.stubGlobal(
      'fetch',
      vi.fn(() => Promise.resolve(new Response(JSON.stringify({ ticket: 'conch_wst_T', expires_at: '2026-10-14T10:00:00Z' }), { status: 201 }))),
    );
    vi.stubGlobal(
      'WebSocket',
      vi.fn((url: string) => {
        throw new Error(`refused ${url}`);
      }),
    );
    const result = await openSocket('ops', 0, { onOpen: () => undefined, onFrame: () => undefined, onClose: () => undefined });
    expect(result).toEqual({ ok: false, failure: 'network' });
    expect(JSON.stringify(result)).not.toContain('conch_wst_T');
  });
});

describe('getVoicePresence', () => {
  it.each([429, 503])('preserves HTTP %i on a failed presence read', async (status) => {
    await signedInFrom(window.localStorage, memberToken);
    const calls = serve(() => new Response(null, { status }));
    expect(await getVoicePresence('red team')).toEqual({ ok: false, failure: 'invalid', status });
    expect(calls.map(({ path }) => path)).toEqual(['/v1/channels/red%20team/voice?schema=conch.voice_presence.v2']);
  });
});

describe('openVoiceSocket', () => {
  it.each(['v2', 'v3'] as const)('opens presence %s after checking server support', async (version) => {
    await signedInFrom(window.localStorage, memberToken);
    const schema = `conch.voice_presence.${version}`;
    const calls = serve((call) => {
      if (call.path === '/v1/ws-tickets') {
        return json({ ticket: 'conch_wst_T', expires_at: '2026-10-14T10:00:00Z' }, 201);
      }
      if (version === 'v2') return json({ code: 'invalid_request', message: 'unsupported voice presence schema' }, 400);
      return json({ schema, channel_id: 1, configured: false, available: false, rooms: [] });
    });

    let opened: URL | undefined;
    vi.stubGlobal('WebSocket', vi.fn(function (url: string) {
      opened = new URL(url);
      return { close: vi.fn() };
    }));
    const result = await openVoiceSocket('red team', { onOpen: vi.fn(), onFrame: vi.fn(), onClose: vi.fn() });
    expect(result.ok).toBe(true);
    expect(calls.map(({ path }) => path)).toEqual([
      '/v1/channels/red%20team/voice?schema=conch.voice_presence.v3',
      '/v1/ws-tickets',
    ]);
    expect(opened?.searchParams.get('schema')).toBe(schema);
  });
});

describe('openVoiceSocket when the probe fails', () => {
  const ticket = () => json({ ticket: 'conch_wst_T', expires_at: '2026-10-14T10:00:00Z' }, 201);
  const v3Body = { schema: 'conch.voice_presence.v3', channel_id: 1, configured: false, available: false, rooms: [] };
  const open = () => openVoiceSocket('red team', { onOpen: vi.fn(), onFrame: vi.fn(), onClose: vi.fn() });
  // opened records the schema of each WebSocket upgrade.
  const stubSocket = (opened: string[]) =>
    vi.stubGlobal('WebSocket', vi.fn(function (url: string) {
      opened.push(new URL(url).searchParams.get('schema') ?? '');
      return { close: vi.fn() };
    }));

  it('selects v2 on the legacy refusal alone', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const opened: string[] = [];
    serve((c) => (c.path === '/v1/ws-tickets' ? ticket() : json({ code: 'invalid_request', message: 'schema must name a presence document' }, 400)));
    stubSocket(opened);
    expect((await open()).ok).toBe(true);
    expect(opened).toEqual(['conch.voice_presence.v2']);
  });

  it.each([
    { name: 'network failure', answer: () => Promise.reject(new TypeError('offline')), failure: 'network' },
    { name: '500', answer: () => json({ code: 'internal', message: 'x' }, 500), failure: 'invalid' },
    { name: '503', answer: () => json({ code: 'unavailable', message: 'x' }, 503), failure: 'invalid' },
    { name: '429', answer: () => json({ code: 'rate_limited', message: 'x' }, 429), failure: 'invalid' },
    { name: '400 with another code', answer: () => json({ code: 'forbidden', message: 'x' }, 400), failure: 'invalid' },
    { name: 'malformed v3 body', answer: () => json({ schema: 'conch.voice_presence.v3' }), failure: 'invalid' },
  ])('does not select v2 on $name, and opens no socket', async ({ answer, failure }) => {
    await signedInFrom(window.localStorage, memberToken);
    const opened: string[] = [];
    const calls: string[] = [];
    vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL) => {
      calls.push(typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url);
      return Promise.resolve().then(answer);
    }));
    stubSocket(opened);
    const result = await open();
    expect(result.ok).toBe(false);
    if (!result.ok) expect(result.failure).toBe(failure);
    expect(opened).toEqual([]);
    expect(calls.some((p) => p.includes('/ws-tickets'))).toBe(false);
  });

  it('ends on v3 when a re-probe succeeds after a transient failure', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const opened: string[] = [];
    let probes = 0;
    serve((c) => {
      if (c.path === '/v1/ws-tickets') return ticket();
      probes++;
      return probes === 1 ? json({ code: 'unavailable', message: 'x' }, 503) : json(v3Body);
    });
    stubSocket(opened);
    expect((await open()).ok).toBe(false);
    expect((await open()).ok).toBe(true);
    expect(opened).toEqual(['conch.voice_presence.v3']);
  });

  it('takes the unauthorized path on a 401', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const opened: string[] = [];
    serve(() => json({ code: 'unauthorized', message: 'x' }, 401));
    stubSocket(opened);
    expect(await open()).toEqual({ ok: false, failure: 'unauthorized' });
    expect(opened).toEqual([]);
    expect(hasToken()).toBe(false);
  });
});

// Issue #439: where the credential is kept depends on whose it is.
describe('where the credential is kept', () => {
  it.each([
    { role: 'member', token: memberToken, lasting: true },
    { role: 'operator', token: operatorToken, lasting: false },
  ])('keeps a $role credential lasting: $lasting', async ({ token, lasting }) => {
    const calls = serve(whoami);
    const result = await signIn(token);
    expect(result.ok).toBe(true);
    if (!lasting) {
      // Nothing is stored, or sent, before the operator warning is accepted.
      expect(window.localStorage.length + window.sessionStorage.length).toBe(0);
      expect((await listChannels()).ok).toBe(false);
      expect(continueAsOperator()).toBe(true);
    }
    expect(window.localStorage.getItem(key)).toBe(lasting ? token : null);
    expect(window.sessionStorage.getItem(key)).toBe(lasting ? null : token);
    expect(hasToken()).toBe(true);
    // Calls from now on carry this credential.
    await whoAmI();
    expect(calls.at(-1)?.auth).toBe(`Bearer ${token}`);
  });

  it('restores the lasting credential in a new tab, as after closing the browser', async () => {
    window.localStorage.setItem(key, memberToken);
    const calls = serve(whoami);
    expect(await restore()).toEqual({ ok: true, value: { principal: member, warn: false } });
    expect(calls[0]?.auth).toBe(`Bearer ${memberToken}`);
  });

  it("prefers this tab's own operator credential to the lasting one", async () => {
    window.localStorage.setItem(key, memberToken);
    window.sessionStorage.setItem(key, operatorToken);
    const calls = serve(whoami);
    expect(await restore()).toEqual({ ok: true, value: { principal: operator, warn: false } });
    expect(calls.map((c) => c.auth)).toEqual([`Bearer ${operatorToken}`]);
  });

  it('drops the lasting credential on a 401', async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => json({}, 401));
    expect(await listChannels()).toEqual({ ok: false, failure: 'unauthorized' });
    expect(window.localStorage.getItem(key)).toBeNull();
  });

  it('does not drop a credential another tab stored after this one read its own', async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => {
      // Another tab signs in as someone else while the request is out.
      window.localStorage.setItem(key, otherMemberToken);
      return json({}, 401);
    });
    await listChannels();
    expect(window.localStorage.getItem(key)).toBe(otherMemberToken);
  });

  // Security review M1, scenario A: an operator tab's credential is refused;
  // the next call must not go out with the member credential that lasts in
  // the browser.
  it("does not fall through to the lasting member credential after the operator tab's 401", async () => {
    window.localStorage.setItem(key, memberToken);
    await signedInFrom(window.sessionStorage, operatorToken);
    const calls = serve((c) => (c.auth === `Bearer ${operatorToken}` ? json({}, 401) : json({ channels: [] })));
    // A parallel load, then a socket ticket and a queued post behind it.
    const results = await Promise.all([listChannels(), listChannels()]);
    expect(results.every((r) => !r.ok && r.failure === 'unauthorized')).toBe(true);
    expect(await openSocket('ops', 0, { onOpen: () => undefined, onFrame: () => undefined, onClose: () => undefined })).toEqual({ ok: false, failure: 'unauthorized' });
    expect(await postMessage('ops', 'hello')).toEqual({ ok: false, outcome: 'unauthorized' });
    expect(calls.map((c) => c.auth).filter((a) => a !== `Bearer ${operatorToken}`)).toEqual([]);
    expect(window.sessionStorage.getItem(key)).toBeNull();
    // The member's lasting credential is left where it is, for a sign-in.
    expect(window.localStorage.getItem(key)).toBe(memberToken);
  });

  // Security review M1, scenario B: another tab replaces the lasting
  // credential with another person's; this page, still showing the first
  // person, must not send it.
  it('does not send a replaced lasting credential under the old identity', async () => {
    await signedInFrom(window.localStorage, memberToken);
    window.localStorage.setItem(key, otherMemberToken);
    const calls = serve(() => json({ channels: [] }));
    expect(await listChannels()).toEqual({ ok: false, failure: 'unauthorized' });
    expect(await postMessage('ops', 'hello')).toEqual({ ok: false, outcome: 'unauthorized' });
    expect(await whoAmI()).toEqual({ ok: false, failure: 'unauthorized' });
    expect(calls).toEqual([]);
    // The other person's credential is theirs: left alone.
    expect(window.localStorage.getItem(key)).toBe(otherMemberToken);
  });

  // Security review L1: an operator credential found in localStorage is not
  // kept there; it is held back for the warning.
  it('takes an operator credential out of the lasting place and holds it for the warning', async () => {
    window.localStorage.setItem(key, operatorToken);
    const calls = serve(whoami);
    expect(await restore()).toEqual({ ok: true, value: { principal: operator, warn: true } });
    expect(window.localStorage.getItem(key)).toBeNull();
    // Not signed in until the warning is accepted: nothing is sent with it.
    expect(await listChannels()).toEqual({ ok: false, failure: 'unauthorized' });
    expect(calls).toHaveLength(1);
    expect(continueAsOperator()).toBe(true);
    expect(window.sessionStorage.getItem(key)).toBe(operatorToken);
    expect(window.localStorage.getItem(key)).toBeNull();
    await whoAmI();
    expect(calls.at(-1)?.auth).toBe(`Bearer ${operatorToken}`);
  });

  // Issue #3161: the member shape (a full-scope credential of an account with
  // a password, an expiry and no idle bound) is a script's credential's shape
  // too, so it is kept to last only where /healthz says operators_as_members.
  describe('an operator credential of a member’s shape in the lasting place', () => {
    const shaped = { ...operator, auth: { scope: 'full', password_set: true, setup_complete: true, expires_at: '2099-10-23T12:00:00.000Z' } };
    const answer = (healthz: () => Response) => (c: Call) => (c.path.endsWith('/healthz') ? healthz() : c.auth === `Bearer ${operatorToken}` ? json(shaped) : json({}, 401));

    it('is kept, with no warning, when /healthz says operators_as_members', async () => {
      window.localStorage.setItem(key, operatorToken);
      serve(answer(() => json({ status: 'ok', version: 'v1', db: 'ok', voice: 'not_configured', operators_as_members: true })));
      expect(await restore()).toEqual({ ok: true, value: { principal: shaped, warn: false } });
      expect(window.localStorage.getItem(key)).toBe(operatorToken);
    });

    it.each([
      { name: 'the field is absent (a required server)', healthz: () => json({ status: 'ok', version: 'v1', db: 'ok', voice: 'not_configured' }) },
      { name: 'the field is false', healthz: () => json({ status: 'ok', version: 'v1', db: 'ok', voice: 'not_configured', operators_as_members: false }) },
      { name: '/healthz cannot be reached', healthz: (): Response => { throw new TypeError('Failed to fetch'); } },
      { name: '/healthz answers something that is not a health document', healthz: () => json({ nothing: true }, 500) },
    ])('is taken out and held for the warning when $name', async ({ healthz }) => {
      window.localStorage.setItem(key, operatorToken);
      serve(answer(healthz));
      expect(await restore()).toEqual({ ok: true, value: { principal: shaped, warn: true } });
      expect(window.localStorage.getItem(key)).toBeNull();
      expect(continueAsOperator()).toBe(true);
      expect(window.sessionStorage.getItem(key)).toBe(operatorToken);
    });
  });

  it('signs out from the warning after a restore with nothing kept', async () => {
    window.localStorage.setItem(key, operatorToken);
    const calls = serve(whoami);
    await restore();
    expect(await signOut()).toBe(true);
    expect(continueAsOperator()).toBe(false);
    expect(window.localStorage.length + window.sessionStorage.length).toBe(0);
    expect(calls).toHaveLength(1);
  });
});

// Issue #3161: an operator's own password sign-in is kept to last only when
// its shape is a member's credential's and /healthz says operators_as_members:
// one answer, for the place and for the warning. Otherwise it is this tab's,
// and the warning's Continue has the credential to continue with.
describe('an operator’s password sign-in', () => {
  const shaped = { ...operator, auth: { scope: 'full', password_set: true, setup_complete: true, expires_at: '2099-10-23T12:00:00.000Z' } };
  const signedIn = { next: 'signed_in', principal: { id: 1, kind: 'human', name: 'nick', created_at: '2026-12-01T00:00:00.000Z' }, credential: { id: 9, principal_id: 1, label: 'browser', created_at: '2026-12-01T00:00:00.000Z' }, token: operatorToken };
  const healthz = { status: 'ok', version: 'v1', db: 'ok', voice: 'not_configured', operators_as_members: true };
  const answer = (health: () => Response) => (c: Call) =>
    c.path.endsWith('/healthz') ? health() : c.path.endsWith('/v1/login') ? json(signedIn) : c.auth === `Bearer ${operatorToken}` ? json(shaped) : json({}, 401);

  it('is kept to last, and not warned about, where /healthz says operators_as_members', async () => {
    serve(answer(() => json(healthz)));
    const result = await signInWithPassword('nick', 'a passphrase');
    expect(result).toMatchObject({ ok: true, asMember: true });
    expect(window.localStorage.getItem(key)).toBe(operatorToken);
    expect(window.sessionStorage.getItem(key)).toBeNull();
  });

  it('does not hold the next sign-in behind a session that was never warned about and then ended', async () => {
    // An idle-bounded operator session (a code-like one, or an older optional
    // server's) is not warned about, so nothing waits on its token.
    let alive = true;
    const bounded = { ...shaped, auth: { ...shaped.auth, idle_expires_at: '2099-10-23T13:00:00.000Z' } };
    serve((c) => (c.path.endsWith('/v1/login') ? json(signedIn) : c.path.endsWith('/healthz') ? json({ ...healthz, operators_as_members: undefined }) : alive && c.auth === `Bearer ${operatorToken}` ? json(bounded) : json({}, 401)));
    expect(await signInWithPassword('nick', 'a passphrase')).toMatchObject({ ok: true, asMember: false });
    alive = false;
    expect(await listChannels()).toEqual({ ok: false, failure: 'unauthorized' });
    alive = true;
    expect(await signInWithPassword('nick', 'a passphrase')).toMatchObject({ ok: true });
  });

  it.each([
    { name: 'the field is absent', health: () => json({ ...healthz, operators_as_members: undefined }) },
    { name: '/healthz cannot be reached', health: (): Response => { throw new TypeError('Failed to fetch'); } },
  ])('stays in the tab, is warned about, and Continue works when $name', async ({ health }) => {
    serve(answer(health));
    const result = await signInWithPassword('nick', 'a passphrase');
    expect(result).toMatchObject({ ok: true, asMember: false });
    expect(window.localStorage.getItem(key)).toBeNull();
    expect(window.sessionStorage.getItem(key)).toBe(operatorToken);
    expect(continueAsOperator()).toBe(true);
    expect(window.sessionStorage.getItem(key)).toBe(operatorToken);
  });
});

// Issue #3170: the code's step is kept as the password's is. Where /healthz
// says operators_as_members, the server gives an operator with an
// authenticator a member's credential for the code (completeOperatorSessionTx),
// and it is kept to last, as the password-only operator's is. Without that
// word it is this tab's. A required server's session has an idle bound, which
// never has the member's shape, and is never kept to last.
describe('an operator’s code-step sign-in', () => {
  const shaped = { ...operator, auth: { scope: 'full', password_set: true, setup_complete: true, totp_enrolled: true, expires_at: '2099-10-23T12:00:00.000Z' } };
  const bounded = { ...shaped, auth: { ...shaped.auth, idle_expires_at: '2099-10-23T13:00:00.000Z' } };
  const challenged = { next: 'totp', challenge: `conch_chal_${'C'.repeat(43)}`, challenge_expires_at: '2099-10-23T12:05:00.000Z' };
  const signedIn = { next: 'signed_in', principal: { id: 1, kind: 'human', name: 'nick', created_at: '2026-12-01T00:00:00.000Z' }, credential: { id: 9, principal_id: 1, label: 'browser', created_at: '2026-12-01T00:00:00.000Z' }, token: operatorToken };
  const healthz = { status: 'ok', version: 'v1', db: 'ok', voice: 'not_configured', operators_as_members: true };
  const answer = (health: () => Response, who: object = shaped) => (c: Call) =>
    c.path.endsWith('/healthz') ? health()
      : c.path.endsWith('/v1/login') ? json(challenged)
        : c.path.endsWith('/v1/login/totp') ? json(signedIn)
          : c.auth === `Bearer ${operatorToken}` ? json(who) : json({}, 401);
  const signInBoth = async () => {
    expect(await signInWithPassword('nick', 'a passphrase')).toMatchObject({ ok: false, failure: 'totp' });
    return signInWithCode('123456');
  };

  it('is kept to last, as a member’s is, where /healthz says operators_as_members', async () => {
    serve(answer(() => json(healthz)));
    expect(await signInBoth()).toEqual({ ok: true, value: shaped });
    expect(window.localStorage.getItem(key)).toBe(operatorToken);
    expect(window.sessionStorage.getItem(key)).toBeNull();
    expect(heldPlace()).toBe('lasting');
    // A later load finds it and keeps it there, with no warning.
    expect(await restore()).toEqual({ ok: true, value: { principal: shaped, warn: false } });
    expect(window.localStorage.getItem(key)).toBe(operatorToken);
  });

  it.each([
    { name: 'the field is absent', health: () => json({ ...healthz, operators_as_members: undefined }) },
    { name: 'the field is false', health: () => json({ ...healthz, operators_as_members: false }) },
    { name: '/healthz cannot be reached', health: (): Response => { throw new TypeError('Failed to fetch'); } },
  ])('stays in this tab when $name', async ({ health }) => {
    serve(answer(health));
    expect(await signInBoth()).toEqual({ ok: true, value: shaped });
    expect(window.localStorage.getItem(key)).toBeNull();
    expect(window.sessionStorage.getItem(key)).toBe(operatorToken);
    expect(heldPlace()).toBe('tab');
  });

  it('never keeps a required server’s idle-bounded session to last, whatever /healthz says', async () => {
    serve(answer(() => json(healthz), bounded));
    expect(await signInBoth()).toEqual({ ok: true, value: bounded });
    expect(window.localStorage.getItem(key)).toBeNull();
    expect(window.sessionStorage.getItem(key)).toBe(operatorToken);
    expect(heldPlace()).toBe('tab');
  });
});

describe('signOut', () => {
  it('revokes the credential in use on the server, then forgets it', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const calls = serve((c) => (c.path === '/v1/credentials/current' ? new Response(null, { status: 204 }) : json({}, 404)));
    expect(await signOut()).toBe(true);
    expect(calls).toEqual([{ path: '/v1/credentials/current', method: 'DELETE', auth: `Bearer ${memberToken}` }]);
    expect(window.localStorage.getItem(key)).toBeNull();
    expect(hasToken()).toBe(false);
    // Signed out: nothing more is sent with it, even if it were stored again.
    window.localStorage.setItem(key, memberToken);
    expect(await listChannels()).toEqual({ ok: false, failure: 'unauthorized' });
    expect(calls).toHaveLength(1);
  });

  it.each([
    { name: 'no answer', answer: (): Response => { throw new TypeError('Failed to fetch'); }, told: false },
    { name: 'a refusal', answer: () => json({ code: 'last_operator', message: 'no' }, 409), told: false },
    { name: 'a server error', answer: () => json({ code: 'internal_error', message: 'no' }, 500), told: false },
    { name: 'a credential already dead', answer: () => json({}, 401), told: true },
  ])('forgets the credential here after $name, and says whether the server was told', async ({ answer, told }) => {
    await signedInFrom(window.sessionStorage, operatorToken);
    serve(answer);
    expect(await signOut()).toBe(told);
    expect(window.sessionStorage.getItem(key)).toBeNull();
    expect(hasToken()).toBe(false);
  });

  it('asks nothing of the server when not signed in', async () => {
    const calls = serve(() => json({}, 500));
    expect(await signOut()).toBe(true);
    expect(calls).toEqual([]);
  });
});

describe('signOutEverywhere', () => {
  it('revokes every credential of the person, then forgets this one', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const calls = serve(() => json({ revoked: 3 }));
    expect(await signOutEverywhere(2)).toEqual({ ok: true, value: 3 });
    expect(calls).toEqual([{ path: '/v1/principals/2/credentials/revoke-all', method: 'POST', auth: `Bearer ${memberToken}` }]);
    expect(window.localStorage.getItem(key)).toBeNull();
  });

  it.each([
    { name: 'no answer', answer: (): Response => { throw new TypeError('Failed to fetch'); }, want: { ok: false, failure: 'network' } },
    { name: 'the last operator refused', answer: () => json({ code: 'last_operator', message: 'no' }, 409), want: { ok: false, failure: 'invalid', code: 'last_operator' } },
  ])('keeps the person signed in after $name', async ({ answer, want }) => {
    await signedInFrom(window.localStorage, memberToken);
    serve(answer);
    expect(await signOutEverywhere(2)).toEqual(want);
    expect(window.localStorage.getItem(key)).toBe(memberToken);
    const calls = serve(whoami);
    expect((await whoAmI()).ok).toBe(true);
    expect(calls[0]?.auth).toBe(`Bearer ${memberToken}`);
  });

  it('forgets the credential on a success whose body is unreadable', async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => new Response('{', { status: 200 }));
    expect(await signOutEverywhere(2)).toEqual({ ok: true, value: null });
    expect(window.localStorage.getItem(key)).toBeNull();
  });
});

describe('your sign-ins', () => {
  const mine = { id: 9, label: 'sign-in link 3', created_at: '2026-10-17T09:30:00.000Z', renews: true, current: true };

  it('lists them with the stored credential', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const calls = serve(() => json({ credentials: [mine] }));
    expect(await listSignIns()).toEqual({ ok: true, value: [mine] });
    expect(calls).toEqual([{ path: '/v1/credentials/mine', method: 'GET', auth: `Bearer ${memberToken}` }]);
  });

  it('refuses a list that is not the schema’s shape', async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => json({ credentials: [{ ...mine, id: 'nine' }] }));
    expect(await listSignIns()).toEqual({ ok: false, failure: 'invalid' });
  });

  it.each([
    { name: 'ended', answer: () => new Response(null, { status: 204 }), want: { ok: true, value: null } },
    { name: 'no answer', answer: (): Response => { throw new TypeError('Failed to fetch'); }, want: { ok: false, failure: 'network' } },
    { name: 'not the caller’s', answer: () => json({ code: 'credential_not_found', message: 'credential not found' }, 404), want: { ok: false, failure: 'invalid', code: 'credential_not_found' } },
  ])('ends another by id: $name, and this credential is kept', async ({ answer, want }) => {
    await signedInFrom(window.localStorage, memberToken);
    const calls = serve(answer);
    expect(await endSignIn(8)).toEqual(want);
    expect(calls).toEqual([{ path: '/v1/credentials/mine/8', method: 'DELETE', auth: `Bearer ${memberToken}` }]);
    expect(window.localStorage.getItem(key)).toBe(memberToken);
  });

  it('drops the credential on a 401, as every call does', async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => json({}, 401));
    expect(await endSignIn(8)).toEqual({ ok: false, failure: 'unauthorized' });
    expect(window.localStorage.getItem(key)).toBeNull();
  });
});

describe('onSignedOutElsewhere', () => {
  const event = (init: StorageEventInit) => new StorageEvent('storage', { storageArea: window.localStorage, ...init });

  it.each([
    { name: 'the lasting credential removed', change: () => { window.localStorage.removeItem(key); }, init: { key, oldValue: memberToken, newValue: null }, signsOut: true },
    { name: 'the lasting credential replaced by another', change: () => { window.localStorage.setItem(key, otherMemberToken); }, init: { key, oldValue: memberToken, newValue: otherMemberToken }, signsOut: true },
    { name: 'the storage cleared', change: () => { window.localStorage.clear(); }, init: { key: null }, signsOut: true },
    { name: 'the same credential written again', change: () => { window.localStorage.setItem(key, memberToken); }, init: { key, oldValue: memberToken, newValue: memberToken }, signsOut: false },
    { name: 'another key', change: () => { window.localStorage.removeItem('conch.web.lastChannel'); }, init: { key: 'conch.web.lastChannel', oldValue: 'a', newValue: null }, signsOut: false },
    { name: 'the tab storage', change: () => { window.sessionStorage.removeItem(key); }, init: { key, oldValue: memberToken, newValue: null, storageArea: window.sessionStorage }, signsOut: false },
  ])('$name: signs this tab out = $signsOut', async ({ change, init, signsOut }) => {
    await signedInFrom(window.localStorage, memberToken);
    const callback = vi.fn();
    const stop = onSignedOutElsewhere(callback);
    change();
    window.dispatchEvent(event(init));
    expect(callback).toHaveBeenCalledTimes(signsOut ? 1 : 0);
    stop();
    window.dispatchEvent(event(init));
    expect(callback).toHaveBeenCalledTimes(signsOut ? 1 : 0);
  });

  it('leaves a tab on its own operator credential signed in', async () => {
    window.localStorage.setItem(key, memberToken);
    await signedInFrom(window.sessionStorage, operatorToken);
    const callback = vi.fn();
    const stop = onSignedOutElsewhere(callback);
    window.localStorage.removeItem(key);
    window.dispatchEvent(event({ key, oldValue: memberToken, newValue: null }));
    expect(callback).not.toHaveBeenCalled();
    stop();
  });
});

// Invites (issue #440): the code goes in a POST body only, and the credential
// an invite gives is kept as a member's is.
describe('invites', () => {
  const inviteCode = `conch_inv_${'Z'.repeat(43)}`;
  const joinerToken = 'conch_joiner_secret';
  const joiner = { id: 9, kind: 'human', name: 'wren', role: 'member' };
  const at = '2026-10-16T00:00:00Z';
  const redeemed = {
    principal: { id: 9, kind: 'human', name: 'wren', created_at: at },
    credential: { id: 30, principal_id: 9, label: 'invite', created_at: at },
    token: joinerToken,
  };
  const preview = { kind: 'open', inviter: 'nick', channels: ['red'], voice: false, expires_at: at };
  // Redeeming makes an account with a password, through v2 (issue #713).
  const password = 'correct horse battery staple';

  // sentBodies records the JSON body of each call, by path, on top of serve.
  function sentBodies(): Map<string, unknown> {
    const sent = new Map<string, unknown>();
    const inner = fetch;
    vi.stubGlobal(
      'fetch',
      vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
        if (typeof input === 'string' && typeof init?.body === 'string') sent.set(input, JSON.parse(init.body));
        return inner(input, init);
      }),
    );
    return sent;
  }

  it('previews and redeems with no credential, the code in the body alone, and keeps the new credential to last', async () => {
    const calls = serve((c) =>
      c.path === '/v1/invites/preview'
        ? json(preview)
        : c.path === '/v2/invites/redeem'
          ? json(redeemed, 201)
          : c.auth === `Bearer ${joinerToken}`
            ? json(joiner)
            : json({}, 401),
    );
    const sent = sentBodies();
    expect(await previewInvite(inviteCode)).toEqual({ ok: true, value: preview });
    expect(await redeemInvite(inviteCode, 'wren', password)).toEqual({ ok: true, value: joiner });
    expect(sent.get('/v1/invites/preview')).toEqual({ code: inviteCode });
    expect(sent.get('/v2/invites/redeem')).toEqual({ code: inviteCode, name: 'wren', password });
    expect(calls.map((c) => [c.method, c.path, c.auth])).toEqual([
      ['POST', '/v1/invites/preview', null],
      ['POST', '/v2/invites/redeem', null],
      ['GET', '/v1/whoami', `Bearer ${joinerToken}`],
    ]);
    expect(calls.some((c) => c.path.includes(inviteCode))).toBe(false);
    expect(window.localStorage.getItem(key)).toBe(joinerToken);
    expect(window.sessionStorage.length).toBe(0);
    // Pinned: calls from now on carry it.
    await whoAmI();
    expect(calls.at(-1)?.auth).toBe(`Bearer ${joinerToken}`);
  });

  it('will not redeem while someone is signed in: they are signed out first', async () => {
    await signedInFrom(window.localStorage, memberToken);
    expect(heldElsewhere()).toBe(true);
    const calls = serve(() => json(redeemed, 201));
    expect(await redeemInvite(inviteCode, 'wren', password)).toEqual({ ok: false, failure: 'held' });
    expect(calls).toEqual([]);
    expect(window.localStorage.getItem(key)).toBe(memberToken);
  });

  // Security review of #440, item 1: a credential that restore could not
  // check (no answer) is neither pinned nor dropped. Redeeming must not write
  // over it or beside it.
  it.each([
    // A: an operator's tab credential would win over the joiner's at the next load.
    { scenario: 'A, an operator tab credential', storage: () => window.sessionStorage, token: operatorToken },
    // B: a member's lasting credential would be overwritten, never revoked.
    { scenario: 'B, a member lasting credential', storage: () => window.localStorage, token: memberToken },
  ])('will not redeem over a sign-in that could not be checked: $scenario', async ({ storage, token }) => {
    storage().setItem(key, token);
    serve((): Response => {
      throw new TypeError('Failed to fetch');
    });
    expect(await restore()).toEqual({ ok: false, failure: 'network' });
    // The server is back, but this page never checked the stored credential.
    const calls = serve((c) => (c.path === '/v2/invites/redeem' ? json(redeemed, 201) : json(joiner)));
    expect(heldElsewhere()).toBe(true);
    expect(await redeemInvite(inviteCode, 'wren', password)).toEqual({ ok: false, failure: 'held' });
    expect(calls).toEqual([]);
    expect(storage().getItem(key)).toBe(token);
    expect(window.localStorage.length + window.sessionStorage.length).toBe(1);
  });

  it('will not redeem while an operator credential waits behind the warning', async () => {
    serve(whoami);
    await signIn(operatorToken);
    expect(window.localStorage.length + window.sessionStorage.length).toBe(0);
    const calls = serve(() => json(redeemed, 201));
    expect(await redeemInvite(inviteCode, 'wren', password)).toEqual({ ok: false, failure: 'held' });
    expect(calls).toEqual([]);
    // Signing out of the warning lets it go ahead.
    expect(await signOut()).toBe(true);
    expect(heldElsewhere()).toBe(false);
  });

  it.each([
    {
      name: 'an invalid invite',
      answer: () => json({ code: 'invite_invalid', message: 'this invite is not valid' }, 404),
      want: { ok: false, failure: 'invalid', code: 'invite_invalid', message: 'this invite is not valid' },
    },
    {
      name: 'a taken name',
      answer: () => json({ code: 'principal_exists', message: 'that name is taken; choose another' }, 409),
      want: { ok: false, failure: 'invalid', code: 'principal_exists', message: 'that name is taken; choose another' },
    },
    {
      name: 'a rate limit',
      answer: () => new Response(JSON.stringify({ code: 'rate_limited', message: 'too many' }), { status: 429, headers: { 'Retry-After': '42' } }),
      want: { ok: false, failure: 'invalid', code: 'rate_limited', message: 'too many', retryAfter: 42 },
    },
    { name: 'no answer', answer: (): Response => { throw new TypeError('Failed to fetch'); }, want: { ok: false, failure: 'network' } },
    { name: 'a body of another shape', answer: () => json({ token: joinerToken }, 201), want: { ok: false, failure: 'invalid' } },
  ])('keeps nothing after $name', async ({ answer, want }) => {
    serve(answer);
    expect(await redeemInvite(inviteCode, 'wren', password)).toEqual(want);
    expect(window.localStorage.length + window.sessionStorage.length).toBe(0);
    expect(hasToken()).toBe(false);
  });

  it('revokes the new credential, then says the account was made but not kept, when the browser refuses storage', async () => {
    const calls = serve((c) => (c.path === '/v2/invites/redeem' ? json(redeemed, 201) : new Response(null, { status: 204 })));
    const blocked = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new DOMException('blocked', 'SecurityError');
    });
    expect(await redeemInvite(inviteCode, 'wren', password)).toEqual({ ok: false, failure: 'unkept' });
    blocked.mockRestore();
    expect(calls).toEqual([
      { path: '/v2/invites/redeem', method: 'POST', auth: null },
      { path: '/v1/credentials/current', method: 'DELETE', auth: `Bearer ${joinerToken}` },
    ]);
    expect(hasToken()).toBe(false);
    // Nothing is pinned: no call goes out with it.
    expect(await whoAmI()).toEqual({ ok: false, failure: 'unauthorized' });
    expect(calls).toHaveLength(2);
  });

  it('still says unkept when the revocation gets no answer', async () => {
    serve((c): Response => {
      if (c.path === '/v2/invites/redeem') return json(redeemed, 201);
      throw new TypeError('Failed to fetch');
    });
    const blocked = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new DOMException('blocked', 'SecurityError');
    });
    expect(await redeemInvite(inviteCode, 'wren', password)).toEqual({ ok: false, failure: 'unkept' });
    blocked.mockRestore();
  });

  it('never leaves an operator credential to last: whoami saying operator drops it', async () => {
    const calls = serve((c) => (c.path === '/v2/invites/redeem' ? json(redeemed, 201) : json(operator)));
    expect(await redeemInvite(inviteCode, 'wren', password)).toEqual({ ok: false, failure: 'invalid' });
    expect(window.localStorage.length + window.sessionStorage.length).toBe(0);
    expect(hasToken()).toBe(false);
    expect(await listChannels()).toEqual({ ok: false, failure: 'unauthorized' });
    // It is revoked on the server too, with the credential redeeming gave
    // (security review of #493).
    expect(calls.map((c) => c.path)).toEqual(['/v2/invites/redeem', '/v1/whoami', '/v1/credentials/current']);
    expect(calls[2]?.method).toBe('DELETE');
  });

  it('keeps the credential when whoami does not answer after redeeming', async () => {
    serve((c) => (c.path === '/v2/invites/redeem' ? json(redeemed, 201) : json({}, 503)));
    expect(await redeemInvite(inviteCode, 'wren', password)).toEqual({ ok: false, failure: 'unchecked' });
    expect(window.localStorage.getItem(key)).toBe(joinerToken);
  });

  it('lists and closes invites with the signed-in credential', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const invite = {
      id: 4,
      kind: 'personal',
      created_by: 2,
      created_at: at,
      expires_at: at,
      max_uses: 1,
      uses: 0,
      channels: [{ id: 1, name: 'red' }],
      voice: false,
      may_invite: false,
      credential_lifetime_seconds: 60,
    };
    const calls = serve((c) =>
      c.method === 'DELETE' ? new Response(null, { status: 204 }) : json({ invites: [invite] }),
    );
    expect(await listInvites()).toEqual({ ok: true, value: [invite] });
    expect(await closeInvite(4)).toEqual({ ok: true, value: null });
    expect(calls).toEqual([
      { path: '/v1/invites', method: 'GET', auth: `Bearer ${memberToken}` },
      { path: '/v1/invites/4', method: 'DELETE', auth: `Bearer ${memberToken}` },
    ]);
  });

  it('claims and stops a screen share with the signed-in credential (issue #444)', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const share = { principal_id: 2, started_at: at, audio: true };
    const calls = serve((c) => (c.method === 'POST' ? json(share) : new Response(null, { status: 204 })));
    expect(await claimVoiceShare('red team')).toEqual({ ok: true, value: share });
    expect(await stopVoiceShare('red team')).toEqual({ ok: true, value: null });
    expect(calls).toEqual([
      { path: '/v1/channels/red%20team/voice/share', method: 'POST', auth: `Bearer ${memberToken}` },
      { path: '/v1/channels/red%20team/voice/share', method: 'DELETE', auth: `Bearer ${memberToken}` },
    ]);
  });

  it('sends the picker quality as VoiceShareRequestV1 and reads the v2 claim', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const quality = { resolution: '720p', frame_rate: 15 };
    const share = { principal_id: 2, started_at: at, audio: true, quality };
    const request = vi.fn<(input: RequestInfo | URL, init?: RequestInit) => Promise<Response>>().mockResolvedValue(json(share));
    vi.stubGlobal('fetch', request);
    expect(await claimVoiceShare('red team', { resolution: '720p', frameRate: 15 })).toEqual({ ok: true, value: share });
    const [path, init] = request.mock.calls[0] ?? [];
    expect(path).toBe('/v1/channels/red%20team/voice/share');
    expect(init?.method).toBe('POST');
    expect(init?.body).toBe(JSON.stringify({ quality }));
  });

  // Issue #3876: the name is in the body, which a conchd from before it
  // refuses whole. One in the address would be passed over, and a share begun.
  it('names the claim a share goes on with in the body, and nowhere else', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const quality = { resolution: '1440p', frame_rate: 30 };
    const share = { principal_id: 2, started_at: at, audio: true, quality };
    const request = vi
      .fn<(input: RequestInfo | URL, init?: RequestInit) => Promise<Response>>()
      .mockResolvedValueOnce(json(share))
      .mockResolvedValueOnce(json({ code: 'voice_share_stale', message: 'that share has already ended' }, 409));
    vi.stubGlobal('fetch', request);
    expect(await claimVoiceShare('red', { resolution: '1440p', frameRate: 30 }, at)).toEqual({ ok: true, value: share });
    expect(await claimVoiceShare('red', undefined, at)).toEqual({ ok: false, failure: 'invalid', status: 409, code: 'voice_share_stale' });
    expect(request.mock.calls.map(([path, init]) => [path, init?.body])).toEqual([
      ['/v1/channels/red/voice/share?schema=conch.voice_presence.v3', JSON.stringify({ quality, started_at: at })],
      ['/v1/channels/red/voice/share', JSON.stringify({ started_at: at })],
    ]);
  });

  // Issue #3879.
  describe('the join voice is used from', () => {
    const join = 'fake-join-of-a-test-0001';

    it('names it in a session, a claim and the question', async () => {
      await signedInFrom(window.localStorage, memberToken);
      const session = { livekit_url: 'wss://lk.example', identity: 'p2', rooms: [] };
      const request = vi.fn((input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
        if (init?.method !== 'POST') return Promise.resolve(new Response(null, { status: 204 }));
        return Promise.resolve(json(typeof input === 'string' && input.includes('/session') ? session : { principal_id: 2, started_at: at, audio: true }));
      });
      vi.stubGlobal('fetch', request);
      await createVoiceSession('red', { join_id: join, rejoin: true });
      await createVoiceSession('red');
      await voiceJoinStanding('red', join);
      await claimVoiceShare('red', { resolution: '1440p', frameRate: 30 }, at, join);
      await claimVoiceShare('red', undefined, undefined, join);
      await claimVoiceCamera('red', undefined, join);
      await claimVoiceCamera('red', at, join);
      expect(request.mock.calls.map(([path, init]) => [init?.method ?? 'GET', path, init?.body])).toEqual([
        ['POST', '/v1/channels/red/voice/session', JSON.stringify({ join_id: join, rejoin: true })],
        ['POST', '/v1/channels/red/voice/session', undefined],
        ['GET', `/v1/channels/red/voice/session?join=${join}`, undefined],
        ['POST', `/v1/channels/red/voice/share?schema=conch.voice_presence.v3&join=${join}`, JSON.stringify({ quality: { resolution: '1440p', frame_rate: 30 }, started_at: at })],
        ['POST', `/v1/channels/red/voice/share?join=${join}`, undefined],
        ['POST', `/v1/channels/red/voice/camera?join=${join}`, undefined],
        ['POST', `/v1/channels/red/voice/camera?started_at=${encodeURIComponent(at)}&join=${join}`, undefined],
      ]);
    });

    it.each<[string, () => Response, VoiceJoinStanding]>([
      ['204', () => new Response(null, { status: 204 }), 'current'],
      ['409 for a newer join', () => json({ code: 'voice_session_replaced', message: 'you joined voice on another device' }, 409), 'replaced'],
      ['404 from a conchd that cannot tell', () => json({ code: 'voice_session_unknown', message: 'no' }, 404), 'unknown'],
      ['404 from an older conchd', () => new Response('404 page not found', { status: 404 }), 'unknown'],
      ['405 from an older conchd', () => new Response('Method Not Allowed', { status: 405 }), 'unknown'],
      ['another 409', () => json({ code: 'voice_no_session', message: 'no' }, 409), 'unknown'],
      ['200 from something in between', () => new Response('<html></html>', { status: 200 }), 'unknown'],
      ['429', () => json({ code: 'rate_limited', message: 'no' }, 429), 'none'],
      ['503', () => new Response(null, { status: 503 }), 'none'],
      ['no answer', () => { throw new TypeError('Failed to fetch'); }, 'none'],
    ])('reads %s', async (_what, answer, standing) => {
      await signedInFrom(window.localStorage, memberToken);
      serve(answer);
      expect(await voiceJoinStanding('red', join)).toBe(standing);
    });
  });

  it.each([
    { what: 'absent', stored: null, kept: null, read: { resolution: '1080p', frameRate: 30 } },
    { what: 'auto', stored: '{"resolution":"auto","frameRate":30}', kept: { resolution: 'auto', frameRate: 30 }, read: { resolution: 'auto', frameRate: 30 } },
    { what: 'auto with a stray frame rate is 30 fps', stored: '{"resolution":"auto","frameRate":60}', kept: { resolution: 'auto', frameRate: 30 }, read: { resolution: 'auto', frameRate: 30 } },
    { what: 'a concrete choice', stored: '{"resolution":"1080p","frameRate":30}', kept: { resolution: '1080p', frameRate: 30 }, read: { resolution: '1080p', frameRate: 30 } },
    { what: 'an unknown resolution', stored: '{"resolution":"4k","frameRate":30}', kept: null, read: { resolution: '1080p', frameRate: 30 } },
    { what: 'an unknown frame rate', stored: '{"resolution":"auto","frameRate":24}', kept: null, read: { resolution: '1080p', frameRate: 30 } },
    { what: 'not an object', stored: '"auto"', kept: null, read: { resolution: '1080p', frameRate: 30 } },
    { what: 'not json', stored: 'auto', kept: null, read: { resolution: '1080p', frameRate: 30 } },
  ])('keeps the share quality across a reload, Auto included: $what (issue #1659)', ({ stored, kept, read }) => {
    if (stored !== null) window.localStorage.setItem('conch.web.voice.share-quality.v1', stored);
    expect(keptShareQuality()).toEqual(kept);
    expect(readShareQuality()).toEqual(read);
  });

  it('writes Auto as a choice that reads back', () => {
    writeShareQuality({ resolution: 'auto', frameRate: 30 });
    expect(keptShareQuality()).toEqual({ resolution: 'auto', frameRate: 30 });
  });

  it('names the share a release means by its started_at, and passes on a stale answer (issue #487)', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const calls = serve(() => new Response(null, { status: 204 }));
    expect(await stopVoiceShare('red team', '2026-10-16T12:00:04.125Z')).toEqual({ ok: true, value: null });
    expect(calls).toEqual([{ path: '/v1/channels/red%20team/voice/share?started_at=2026-10-16T12%3A00%3A04.125Z', method: 'DELETE', auth: `Bearer ${memberToken}` }]);
    serve(() => json({ code: 'voice_share_stale', message: 'that share has already ended' }, 409));
    expect(await stopVoiceShare('red', '2026-10-16T12:00:04.125Z')).toEqual({ ok: false, failure: 'invalid', code: 'voice_share_stale' });
  });

  // Issue #936: the viewer grant is asked for as publish none with subscribe
  // true, and nothing else; its removal names publish=none.
  it('asks for the viewer grant as publish none, reads its answer, and removes it with ?publish=none (issue #936)', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const grant = { livekit_url: 'wss://lk.example', identity: 'p2.view', room: 'room-name', token: 'viewer-token', publish: 'none', subscribe: true, expires_at: at };
    const calls = serve((c) => (c.method === 'POST' ? json(grant) : new Response(null, { status: 204 })));
    expect(await createVoiceViewer('red team')).toEqual({ ok: true, value: grant });
    expect(await removeVoiceViewer('red team')).toEqual({ ok: true, value: null });
    expect(calls).toEqual([
      { path: '/v1/channels/red%20team/voice/companion', method: 'POST', auth: `Bearer ${memberToken}` },
      { path: '/v1/channels/red%20team/voice/companion?publish=none', method: 'DELETE', auth: `Bearer ${memberToken}` },
    ]);
    const sent = vi.mocked(fetch).mock.calls.find(([, init]) => init?.method === 'POST')?.[1]?.body;
    expect(typeof sent === 'string' ? JSON.parse(sent) : null).toEqual({ publish: 'none', subscribe: true });
  });

  it("answers a refused viewer grant with its status and the server's code, and a malformed one as invalid (issue #936)", async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => json({ code: 'voice_no_session', message: 'no voice here' }, 409));
    expect(await createVoiceViewer('red')).toEqual({ ok: false, failure: 'invalid', status: 409, code: 'voice_no_session' });
    serve(() => json({ code: 'channel_not_found', message: 'no such channel' }, 404));
    expect(await createVoiceViewer('red')).toEqual({ ok: false, failure: 'invalid', status: 404, code: 'channel_not_found' });
    serve(() => json({ identity: 'p2.view' }));
    expect(await createVoiceViewer('red')).toEqual({ ok: false, failure: 'invalid' });
    serve(() => Promise.reject(new Error('offline')));
    expect(await createVoiceViewer('red')).toEqual({ ok: false, failure: 'network' });
  });

  it("answers a refused share claim with its status and the server's code, and a malformed one as invalid", async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => json({ code: 'voice_share_busy', message: 'someone else is sharing in this room' }, 409));
    expect(await claimVoiceShare('red')).toEqual({ ok: false, failure: 'invalid', status: 409, code: 'voice_share_busy' });
    serve(() => json({ principal_id: 0, audio: 'yes' }));
    expect(await claimVoiceShare('red')).toEqual({ ok: false, failure: 'invalid' });
    serve(() => Promise.reject(new Error('offline')));
    expect(await claimVoiceShare('red')).toEqual({ ok: false, failure: 'network' });
  });

  it("answers a refused invite with the server's code and line", async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => json({ code: 'invite_allowance_exceeded', message: 'you already have as many open personal invites as you may' }, 403));
    expect(await createMemberLink({ kind: 'member' })).toEqual({
      ok: false,
      failure: 'invalid',
      code: 'invite_allowance_exceeded',
      message: 'you already have as many open personal invites as you may',
    });
  });

  // Permissions V2 B2b (issue #2949): asking for a member link, reading one's
  // requests, and claiming the approved one, whose answer holds the code.
  describe('member link requests', () => {
    const stamp = '2026-10-14T00:00:00Z';
    const request = {
      id: 8,
      approval_id: 31,
      requester_id: 2,
      requester_name: 'ada',
      channel_id: 4,
      max_uses: 2,
      expires_in_seconds: 86400,
      state: 'pending',
      created_at: stamp,
    };
    const invite = { id: 9, kind: 'member', created_by: 2, created_by_name: 'ada', created_at: stamp, uses: 0, joiners: 0, credential_lifetime_seconds: 60 };

    it('asks with the body given, and answers the request it made', async () => {
      await signedInFrom(window.localStorage, memberToken);
      const calls = serve(() => json(request, 201));
      expect(await askForMemberLink({ note: 'for my sister', max_uses: 2, expires_in_seconds: 86400 })).toEqual({ ok: true, value: request });
      expect(calls).toEqual([{ path: '/v2/invites/requests', method: 'POST', auth: `Bearer ${memberToken}` }]);
      const [, init] = vi.mocked(fetch).mock.calls[0] ?? [];
      expect(JSON.parse(init?.body as string)).toEqual({ note: 'for my sister', max_uses: 2, expires_in_seconds: 86400 });
    });

    it.each(['link_requests_off', 'link_request_not_needed', 'link_request_open', 'channel_archived', 'invalid_request'])(
      'answers a refusal %s with its code',
      async (code) => {
        await signedInFrom(window.localStorage, memberToken);
        serve(() => json({ code, message: 'no' }, 409));
        expect(await askForMemberLink({})).toEqual({ ok: false, failure: 'invalid', code, message: 'no' });
      },
    );

    it('reads the list and whether requests are on, and refuses a malformed one', async () => {
      await signedInFrom(window.localStorage, memberToken);
      const calls = serve(() => json({ requests: [request], requests_on: true }));
      expect(await memberLinkRequests()).toEqual({ ok: true, value: { requests: [request], requests_on: true } });
      expect(calls).toEqual([{ path: '/v2/invites/requests', method: 'GET', auth: `Bearer ${memberToken}` }]);
      serve(() => json({ requests: [request] }));
      expect(await memberLinkRequests()).toEqual({ ok: false, failure: 'invalid' });
    });

    it('keeps a state this bundle does not know, by its name', async () => {
      await signedInFrom(window.localStorage, memberToken);
      serve(() => json({ requests: [{ ...request, state: 'paused_by_aliens' }], requests_on: true }));
      const result = await memberLinkRequests();
      expect(result.ok && result.value.requests[0]?.state).toBe('paused_by_aliens');
    });

    it('claims by id with no body, and hands back the code in the answer only', async () => {
      await signedInFrom(window.localStorage, memberToken);
      const claimed = { request: { ...request, state: 'claimed', invite_id: 9 }, invite, code: 'conch_inv_secret' };
      const calls = serve(() => json(claimed));
      expect(await claimMemberLink(8)).toEqual({ ok: true, value: claimed });
      expect(calls).toEqual([{ path: '/v2/invites/requests/8/claim', method: 'POST', auth: `Bearer ${memberToken}` }]);
      const [, init] = vi.mocked(fetch).mock.calls[0] ?? [];
      expect(init?.body).toBeUndefined();
      // Nothing is kept of it: no storage holds the code.
      for (const storage of [window.localStorage, window.sessionStorage]) {
        for (let i = 0; i < storage.length; i++) expect(storage.getItem(storage.key(i) ?? '')).not.toContain('conch_inv_secret');
      }
    });

    it.each([
      [404, 'link_request_not_found'],
      [409, 'approval_not_approved'],
      [409, 'approval_run_window_passed'],
      [409, 'approval_already_run'],
      [403, 'invite_not_allowed'],
      [403, 'invite_allowance_exceeded'],
      [403, 'invites_paused'],
    ])('answers a claim refused %i %s with its code', async (status, code) => {
      await signedInFrom(window.localStorage, memberToken);
      serve(() => json({ code, message: 'no' }, status));
      expect(await claimMemberLink(8)).toEqual({ ok: false, failure: 'invalid', code, message: 'no' });
    });

    it('answers no reply as network, and a malformed claim as invalid', async () => {
      await signedInFrom(window.localStorage, memberToken);
      serve(() => Promise.reject(new Error('offline')));
      expect(await claimMemberLink(8)).toEqual({ ok: false, failure: 'network' });
      serve(() => json({ code: 'conch_inv_secret' }));
      expect(await claimMemberLink(8)).toEqual({ ok: false, failure: 'invalid' });
    });
  });

  // Issue #1051: a newer server names a permission this bundle does not know.
  // The error document still reads, so the code is passed through rather than
  // dropped with the document.
  it('passes a refusal naming an unknown permission through by its code, and names the permission as the server wrote it', async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => json({ code: 'permission_denied', message: 'no', permission: 'fly_the_server' }, 403));
    expect(await listChannels()).toEqual({ ok: false, failure: 'invalid', code: 'permission_denied', permission: 'fly_the_server' });
  });

  it('reads a whoami naming an unknown permission, and keeps it', async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => json({ ...member, permissions: ['use_voice', 'fly_the_server'] }));
    const result = await whoAmI();
    expect(result.ok).toBe(true);
    if (result.ok) expect(result.value.permissions).toEqual(['use_voice', 'fly_the_server']);
  });
});

// Issue #595: Chromium logs an answer whose body is never read, or is
// cancelled, as a failed request (net::ERR_ABORTED), a 204's included. A call
// whose answer is its status alone reads the body to its end. jsdom gives a
// 204 no body, so the read is watched on the response itself.
describe('answers that are a status alone', () => {
  function noContent(read?: () => Promise<ArrayBuffer>): { res: Response; reads: () => number } {
    const res = new Response(null, { status: 204 });
    const spy = vi.spyOn(res, 'arrayBuffer');
    if (read !== undefined) spy.mockImplementation(read);
    return { res, reads: () => spy.mock.calls.length };
  }

  it("reads a 204 transmit report's body to its end, and the report is answered", async () => {
    await signedInFrom(window.localStorage, memberToken);
    const answers = [noContent(), noContent()];
    let next = 0;
    const calls = serve(() => answers[next++]?.res ?? json({}, 500));
    expect(await reportVoiceTransmit('red team', 'started', new AbortController().signal)).toBe('ok');
    expect(await reportVoiceTransmit('red team', 'stopped', new AbortController().signal)).toBe('ok');
    expect(answers.map((a) => a.reads())).toEqual([1, 1]);
    expect(calls).toEqual([
      { path: '/v1/channels/red%20team/voice/transmit', method: 'POST', auth: `Bearer ${memberToken}` },
      { path: '/v1/channels/red%20team/voice/transmit', method: 'POST', auth: `Bearer ${memberToken}` },
    ]);
  });

  it('still takes a 204 transmit report as answered when its body cannot be read', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const answer = noContent(() => Promise.reject(new DOMException('The operation was aborted.', 'AbortError')));
    serve(() => answer.res);
    expect(await reportVoiceTransmit('red', 'started', new AbortController().signal)).toBe('ok');
    expect(answer.reads()).toBe(1);
  });

  it('sends presence controls through their dedicated route and tolerates a legacy refusal', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const calls = serve(() => json({ code: 'not_found', message: 'not found' }, 404));
    const state = { participant_sid: 'PA_mic', revision: 1, muted: true };
    expect(await reportVoicePresenceState('red team', state)).toBe('done');
    expect(calls).toEqual([
      { path: '/v1/channels/red%20team/voice/presence-state', method: 'PUT', auth: `Bearer ${memberToken}` },
    ]);
  });

  it.each([
    ['voice_no_session', 'retry'],
    ['voice_presence_state_stale', 'done'],
  ] as const)('handles a presence state conflict with code %s', async (code, expected) => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => json({ code, message: 'conflict' }, 409));
    expect(await reportVoicePresenceState('red', { participant_sid: 'PA_mic', revision: 1 })).toBe(expected);
  });

  it('keeps an in-flight presence update alive on navigation and drains a 202 before retrying', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const response = new Response(null, { status: 202 });
    const read = vi.spyOn(response, 'arrayBuffer');
    serve(() => response);
    expect(await reportVoicePresenceState('red', { participant_sid: 'PA_mic', revision: 1 })).toBe('retry');
    expect(fetch).toHaveBeenCalledWith(expect.anything(), expect.objectContaining({ keepalive: true }));
    expect(read).toHaveBeenCalledOnce();
  });

  it('reads the current revision from a stale presence state conflict', async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => json({ code: 'voice_presence_state_stale', message: 'conflict', current_revision: 42 }, 409));
    expect(await reportVoicePresenceState('red', { participant_sid: 'PA_mic', revision: 1 })).toEqual({ currentRevision: 42 });
  });

  it("reads a stopped share's 204 body to its end", async () => {
    await signedInFrom(window.localStorage, memberToken);
    const answer = noContent();
    serve(() => answer.res);
    expect(await stopVoiceShare('red', '2026-10-16T12:00:04.125Z')).toEqual({ ok: true, value: null });
    expect(answer.reads()).toBe(1);
  });

  // Issue #622: the read is in the shared request helper, so every call that
  // answers 204 is covered, not only the two #595 named.
  const unreadable = () => Promise.reject(new DOMException('The operation was aborted.', 'AbortError'));
  const paths: readonly { readonly name: string; readonly run: () => Promise<unknown>; readonly want: unknown; readonly token: string }[] = [
    { name: 'sign-out', run: () => signOut(), want: true, token: memberToken },
    { name: 'ending another sign-in', run: () => endSignIn(8), want: { ok: true, value: null }, token: memberToken },
    { name: 'closing an invite', run: () => closeInvite(4), want: { ok: true, value: null }, token: memberToken },
  ];

  it.each(paths)('reads the 204 body of $name to its end', async ({ run, want, token }) => {
    await signedInFrom(window.localStorage, token);
    const answer = noContent();
    serve(() => answer.res);
    expect(await run()).toEqual(want);
    expect(answer.reads()).toBe(1);
  });

  it.each(paths)('still takes $name as done when the 204 body cannot be read', async ({ run, want, token }) => {
    await signedInFrom(window.localStorage, token);
    const answer = noContent(unreadable);
    serve(() => answer.res);
    expect(await run()).toEqual(want);
  });

  it('reads the 204 body of forgetting a sign-in that could not be checked', async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => Promise.reject(new TypeError('Failed to fetch')));
    expect((await restore()).ok).toBe(false);
    const answer = noContent();
    serve(() => answer.res);
    expect(await forgetStored()).toBe(true);
    expect(answer.reads()).toBe(1);
  });

  it('reads the keepalive session end to its end', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const answer = noContent();
    const calls = serve(() => answer.res);
    void endSession(5);
    await vi.waitFor(() => {
      expect(answer.reads()).toBe(1);
    });
    expect(calls).toEqual([{ path: '/v1/sessions/5', method: 'DELETE', auth: `Bearer ${memberToken}` }]);
  });

  it('does not read a refusal, which the caller reads for its code', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const refusal = json({ code: 'invite_not_found', message: 'no such invite' }, 404);
    const spy = vi.spyOn(refusal, 'arrayBuffer');
    serve(() => refusal);
    expect(await closeInvite(4)).toMatchObject({ ok: false, code: 'invite_not_found' });
    expect(spy).not.toHaveBeenCalled();
  });
});

// Issue #469: signing in, like redeeming, must not write over or beside a
// stored credential that restore could not check (the server did not answer
// at load). forgetStored ends that one first.
describe('signing in over a sign-in that could not be checked', () => {
  async function unchecked(storage: Storage, token: string): Promise<void> {
    storage.setItem(key, token);
    serve((): Response => {
      throw new TypeError('Failed to fetch');
    });
    expect(await restore()).toEqual({ ok: false, failure: 'network' });
  }

  it.each([
    // A: an operator's tab credential would win over the member's at the next load.
    { scenario: 'A, an operator tab credential', storage: () => window.sessionStorage, token: operatorToken },
    // B: another member's lasting credential would be overwritten, never revoked.
    { scenario: 'B, a member lasting credential', storage: () => window.localStorage, token: otherMemberToken },
  ])('is refused: $scenario', async ({ storage, token }) => {
    await unchecked(storage(), token);
    const calls = serve(whoami);
    expect(await signIn(memberToken)).toEqual({ ok: false, failure: 'held' });
    expect(calls).toEqual([]);
    expect(storage().getItem(key)).toBe(token);
    expect(window.localStorage.length + window.sessionStorage.length).toBe(1);
  });

  it('forgets the stored one, revoking it, and then signs in', async () => {
    await unchecked(window.sessionStorage, operatorToken);
    const calls = serve((c) => (c.method === 'DELETE' ? new Response(null, { status: 204 }) : whoami(c)));
    expect(await forgetStored()).toBe(true);
    expect(calls).toEqual([{ path: '/v1/credentials/current', method: 'DELETE', auth: `Bearer ${operatorToken}` }]);
    expect(window.localStorage.length + window.sessionStorage.length).toBe(0);
    expect(heldElsewhere()).toBe(false);
    const result = await signIn(memberToken);
    expect(result.ok).toBe(true);
    expect(window.localStorage.getItem(key)).toBe(memberToken);
  });

  it('forgets it here even when the server cannot be told, and says so', async () => {
    await unchecked(window.localStorage, otherMemberToken);
    serve((): Response => {
      throw new TypeError('Failed to fetch');
    });
    expect(await forgetStored()).toBe(false);
    expect(window.localStorage.length + window.sessionStorage.length).toBe(0);
  });

  // #485 review: forgetting must touch only the credential restore could not
  // check, never one another tab stored since.
  it('does not take over or forget a sign-in another tab made after this page looked', async () => {
    serve(whoami);
    expect(await restore()).toEqual({ ok: false, failure: 'unauthorized' });
    window.localStorage.setItem(key, otherMemberToken);
    const calls = serve(whoami);
    expect(await signIn(memberToken)).toEqual({ ok: false, failure: 'stored' });
    expect(await forgetStored()).toBe(true);
    expect(calls).toEqual([]);
    expect(window.localStorage.getItem(key)).toBe(otherMemberToken);
  });

  it("forgets only this tab's unchecked credential, not the lasting one other tabs use", async () => {
    window.localStorage.setItem(key, otherMemberToken);
    await unchecked(window.sessionStorage, operatorToken);
    const calls = serve((c) => (c.method === 'DELETE' ? new Response(null, { status: 204 }) : whoami(c)));
    expect(await forgetStored()).toBe(true);
    expect(calls).toEqual([{ path: '/v1/credentials/current', method: 'DELETE', auth: `Bearer ${operatorToken}` }]);
    expect(window.sessionStorage.length).toBe(0);
    expect(window.localStorage.getItem(key)).toBe(otherMemberToken);
  });

  it('forgets nothing once the unchecked credential has been replaced', async () => {
    await unchecked(window.localStorage, otherMemberToken);
    window.localStorage.setItem(key, memberToken);
    const calls = serve(whoami);
    expect(await forgetStored()).toBe(true);
    expect(calls).toEqual([]);
    expect(window.localStorage.getItem(key)).toBe(memberToken);
  });

  it('signs in as before when nothing is stored', async () => {
    serve(whoami);
    expect(heldElsewhere()).toBe(false);
    expect((await signIn(memberToken)).ok).toBe(true);
  });
});

describe('voice preferences', () => {
  const tag = `"${'a'.repeat(64)}"`;

  it('reads the document’s tag, and names it in the write it is given to (issue #3581)', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const conditions: (string | null)[] = [];
    let etag: string | null = tag;
    vi.stubGlobal('fetch', vi.fn((_path: string, init: RequestInit) => {
      if (init.method === 'PUT') {
        conditions.push(new Headers(init.headers).get('If-Match'));
        return Promise.resolve(new Response(JSON.stringify({ code: 'conflict', message: 'changed' }), { status: 412 }));
      }
      return Promise.resolve(new Response('{"volumes":[]}', { headers: etag === null ? {} : { ETag: etag } }));
    }));
    expect(await readVoicePreferences()).toEqual({ ok: true, value: { volumes: [] }, tag });
    expect(await writeVoicePreferences({ volumes: [] }, tag)).toMatchObject({ ok: false, status: 412, code: 'conflict' });
    // An older server: no tag, and a write without a condition.
    etag = null;
    expect(await readVoicePreferences()).toEqual({ ok: true, value: { volumes: [] } });
    await writeVoicePreferences({ volumes: [] });
    expect(conditions).toEqual([tag, null]);
  });
});

describe('avatars', () => {
  const version = 'a'.repeat(64);

  it('returns the picture as a Blob when its ETag matches the requested version', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const bytes = new Uint8Array([137, 80, 78, 71]);
    const calls = serve(() => new Response(bytes, {
      headers: { 'Content-Type': AVATAR_MEDIA_TYPE, ETag: `"${version}"` },
    }));

    const result = await fetchAvatar(member.id, version, new AbortController().signal);

    expect(calls).toEqual([{ path: `/v1/principals/2/avatar?v=${version}`, method: 'GET', auth: `Bearer ${memberToken}` }]);
    expect(result.ok).toBe(true);
    if (result.ok) {
      expect(result.value.type).toBe(AVATAR_MEDIA_TYPE);
      expect(new Uint8Array(await result.value.arrayBuffer())).toEqual(bytes);
    }
  });

  it.each([
    ['a different ETag', 200, '"different"', 'invalid'],
    ['no ETag', 200, undefined, 'invalid'],
    ['a matching weak ETag', 200, `W/"${version}"`, 'invalid'],
    ['a missing avatar', 404, undefined, 'unavailable'],
    ['a rate limit', 429, undefined, 'network'],
    ['a server error', 503, undefined, 'network'],
  ] as const)('rejects %s', async (_case, status, etag, failure) => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => new Response('picture', { status, headers: etag === undefined ? {} : { ETag: etag } }));

    expect(await fetchAvatar(member.id, version, new AbortController().signal)).toEqual({ ok: false, failure });
  });

  it('reports a failed avatar request as a network failure', async () => {
    await signedInFrom(window.localStorage, memberToken);
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('Failed to fetch')));

    expect(await fetchAvatar(member.id, version, new AbortController().signal)).toEqual({ ok: false, failure: 'network' });
  });

  it('uploads with the pinned credential and reads the saved avatar metadata', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const avatar = {
      principal_id: member.id,
      sha256: version,
      media_type: AVATAR_MEDIA_TYPE,
      width: 256,
      height: 256,
      size: 20,
      created_at: '2026-12-07T12:00:00Z',
    };
    const calls = serve(() => json(avatar));

    expect(await putAvatar(member.id, new Blob(['picture']), new AbortController().signal)).toEqual({ ok: true, value: avatar });
    expect(calls).toEqual([{ path: '/v1/principals/2/avatar', method: 'PUT', auth: `Bearer ${memberToken}` }]);
  });
});

describe('file attachments', () => {
  const file = {
    schema: 'conch.file.v1',
    id: 17,
    channel_id: 4,
    uploader_id: 2,
    filename: 'screen shot.png',
    media_type: 'image/png',
    size: 3,
    sha256: 'a'.repeat(64),
    created_at: '2026-10-25T12:00:00.000Z',
  };
  const message = (id: number, payload?: unknown) => ({
    schema: 'conch.message.v2',
    id,
    channel_id: 4,
    author_id: 2,
    created_at: '2026-10-25T12:00:00.000Z',
    body: 'caption',
    ...(payload === undefined ? {} : { payload }),
  });

  it('uploads the raw Blob with its filename, declared type and pinned credential', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const bytes = new Blob([new Uint8Array([1, 2, 3])], { type: 'image/png' });
    const request = vi.fn<(input: RequestInfo | URL, init?: RequestInit) => Promise<Response>>().mockResolvedValue(json(file, 201));
    vi.stubGlobal('fetch', request);
    const controller = new AbortController();
    expect(await uploadFile('red team', 'screen shot.png', 'image/png', bytes, controller.signal)).toEqual({ ok: true, file });
    const [path, init] = request.mock.calls[0] ?? [];
    expect(path).toBe('/v2/channels/red%20team/files');
    expect(init?.method).toBe('POST');
    expect(init?.body).toBe(bytes);
    expect(init?.cache).toBe('no-store');
    expect(init?.credentials).toBe('omit');
    expect(init?.signal).toBe(controller.signal);
    const headers = new Headers(init?.headers);
    expect(headers.get('Authorization')).toBe(`Bearer ${memberToken}`);
    expect(headers.get('Content-Type')).toBe('image/png');
    expect(headers.get('Accept')).toBe('application/json');
    expect(headers.get('X-Conch-Filename')).toBe('screen%20shot.png');
  });

  it('downloads the raw bytes privately with the pinned credential', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const bytes = new Uint8Array([137, 80, 78, 71]);
    const request = vi.fn<(input: RequestInfo | URL, init?: RequestInit) => Promise<Response>>().mockResolvedValue(new Response(bytes as BodyInit));
    vi.stubGlobal('fetch', request);
    const result = await fetchFileBytes(17);
    expect(result.ok).toBe(true);
    if (result.ok) expect(new Uint8Array(await result.value.arrayBuffer())).toEqual(bytes);
    const [path, init] = request.mock.calls[0] ?? [];
    expect(path).toBe('/v2/files/17');
    expect(init?.method).toBeUndefined();
    expect(init?.body).toBeUndefined();
    expect(init?.cache).toBe('no-store');
    expect(init?.credentials).toBe('omit');
    expect(new Headers(init?.headers).get('Authorization')).toBe(`Bearer ${memberToken}`);
  });

  it('reads metadata and maps the private 404 to unavailable', async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => json(file));
    expect(await getFileMeta(17)).toEqual({ ok: true, value: file });
    serve(() => json({ code: 'file_not_found', message: 'file not found' }, 404));
    expect(await getFileMeta(17)).toEqual({ ok: false, failure: 'unavailable' });
    expect(await fetchFileBytes(17)).toEqual({ ok: false, failure: 'unavailable' });
  });

  it('builds the registered payload and posts it as JSON', async () => {
    const ids = [7, 11];
    const payload = fileAttachmentPayload(ids);
    ids.push(13);
    expect(payload).toEqual({ schema: 'conch.file_attachment.v1', data: { file_ids: [7, 11] } });
    await signedInFrom(window.localStorage, memberToken);
    const answer = message(20, payload);
    const request = vi.fn<(input: RequestInfo | URL, init?: RequestInit) => Promise<Response>>().mockResolvedValue(json({ message: answer }, 201));
    vi.stubGlobal('fetch', request);
    expect(await postMessage('red team', 'caption', undefined, payload)).toEqual({ ok: true, message: answer });
    const [path, init] = request.mock.calls[0] ?? [];
    expect(path).toBe('/v2/channels/red%20team/messages');
    expect(init?.body).toBe(JSON.stringify({ body: 'caption', payload }));
  });

  it('posts a reply with a root and no audience override', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const answer = { ...message(20), thread_root_id: 7 };
    const request = vi.fn<(input: RequestInfo | URL, init?: RequestInit) => Promise<Response>>().mockResolvedValue(json({ message: answer }, 201));
    vi.stubGlobal('fetch', request);
    expect(await postMessage('red team', 'reply', undefined, undefined, 7)).toEqual({ ok: true, message: answer });
    const [path, init] = request.mock.calls[0] ?? [];
    expect(path).toBe('/v2/channels/red%20team/messages');
    expect(init?.body).toBe(JSON.stringify({ body: 'reply', thread_root_id: 7 }));
  });

  it("passes through an upload refusal's code and line", async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => json({ code: 'file_too_large', message: 'a file may be at most 10 bytes' }, 413));
    expect(await uploadFile('red', 'x.png', 'image/png', new Blob(['x']), new AbortController().signal)).toEqual({
      ok: false,
      outcome: 'refused',
      code: 'file_too_large',
      reason: 'a file may be at most 10 bytes',
    });
  });

  it('calls an undocumented upload refusal an upload, not a message', async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => new Response('no', { status: 502 }));
    expect(await uploadFile('red', 'x.png', 'image/png', new Blob(['x']), new AbortController().signal)).toEqual({
      ok: false,
      outcome: 'refused',
      reason: 'The server refused the upload',
    });
  });

  it('distinguishes upload cancellation from a network failure', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const controller = new AbortController();
    vi.stubGlobal('fetch', vi.fn((_input: RequestInfo | URL, init?: RequestInit) => new Promise<Response>((_resolve, reject) => {
      init?.signal?.addEventListener('abort', () => {
        reject(new DOMException('aborted', 'AbortError'));
      }, { once: true });
    })));
    const pending = uploadFile('red', 'x.png', 'image/png', new Blob(['x']), controller.signal);
    controller.abort();
    expect(await pending).toEqual({ ok: false, outcome: 'cancelled' });
    serve(() => Promise.reject(new TypeError('Failed to fetch')));
    expect(await uploadFile('red', 'x.png', 'image/png', new Blob(['x']), new AbortController().signal)).toEqual({ ok: false, outcome: 'network' });
  });

  it.each([
    { name: 'upload', run: () => uploadFile('red', 'x.png', 'image/png', new Blob(['x']), new AbortController().signal) },
    { name: 'download', run: () => fetchFileBytes(17) },
  ])('drops the pinned credential after a $name 401', async ({ run }) => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => json({}, 401));
    expect(await run()).toMatchObject({ ok: false });
    expect(window.localStorage.getItem(key)).toBeNull();
  });

  it('reads an ascending thread page with its cursor', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const found = message(9);
    const calls = serve(() => json({ messages: [found], next_after: 9 }));
    expect(await loadThread('red team', 7, 8)).toEqual({ ok: true, value: { messages: [found], next_after: 9 } });
    expect(calls).toEqual([{ path: '/v2/channels/red%20team/messages?thread=7&after=8&limit=100', method: 'GET', auth: `Bearer ${memberToken}` }]);
  });

  it('reads one forward page for result context', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const found = message(9);
    const calls = serve(() => json({ messages: [found] }));
    expect(await loadMessagesAfter('red team', 8)).toEqual({ ok: true, value: [found] });
    expect(calls).toEqual([{ path: '/v2/channels/red%20team/messages?order=asc&limit=100&after=8', method: 'GET', auth: `Bearer ${memberToken}` }]);
  });

  it('searches with an encoded query and an exclusive cursor', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const found = message(9);
    const calls = serve(() => json({ messages: [found], next_before: 9 }));
    expect(await searchMessages('red team', 'alpha & beta', 10)).toEqual({ ok: true, value: { messages: [found], next_before: 9 } });
    expect(calls).toEqual([{ path: '/v2/channels/red%20team/messages/search?q=alpha+%26+beta&limit=100&before=10', method: 'GET', auth: `Bearer ${memberToken}` }]);
  });

  it('rejects a malformed search response', async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => json({ messages: [{ id: 9 }] }));
    expect(await searchMessages('red', 'alpha')).toEqual({ ok: false, failure: 'invalid' });
  });

  it('follows ascending history cursors for uncertain-send reconciliation', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const first = message(10);
    const second = message(11);
    const calls = serve((call) => call.path.endsWith('after=0')
      ? json({ messages: [first], next_after: 10 })
      : json({ messages: [second] }));
    expect(await loadMessagesAscending('red team', 0)).toEqual({ ok: true, complete: true, value: [first, second] });
    expect(calls.map((call) => call.path)).toEqual([
      '/v2/channels/red%20team/messages?order=asc&limit=100&after=0',
      '/v2/channels/red%20team/messages?order=asc&limit=100&after=10',
    ]);
  });

  it('marks a history walk incomplete when a matching message is beyond the page cap', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const pages = Array.from({ length: 101 }, (_, index) => message(index + 1));
    const calls = serve((call) => {
      const after = Number(new URL(call.path, 'https://conch.test').searchParams.get('after'));
      return json({ messages: [pages[after]], ...(after < 100 ? { next_after: after + 1 } : {}) });
    });
    const result = await loadMessagesAscending('red', 0);
    expect(result).toEqual({ ok: true, complete: false, value: pages.slice(0, 100) });
    expect(calls).toHaveLength(100);
    expect(calls.some((call) => call.path.endsWith('after=100'))).toBe(false);
  });

  it.each([
    { name: 'non-advancing', next: 10 },
    { name: 'malformed', next: -1 },
  ])('marks a history walk with a $name cursor incomplete', async ({ next }) => {
    await signedInFrom(window.localStorage, memberToken);
    const first = message(11);
    const calls = serve(() => json({ messages: [first], next_after: next }));
    expect(await loadMessagesAscending('red', 10)).toEqual({ ok: true, complete: false, value: [first] });
    expect(calls).toHaveLength(1);
  });
});

// Issue #845: the author's edit of their own text, and its earlier versions.
describe('message editing', () => {
  const edited = { schema: 'conch.message.v2', id: 42, channel_id: 7, author_id: 2, created_at: '2026-10-30T12:34:56.789Z', body: 'hello', edited_at: '2026-10-30T12:40:02.105Z' };

  it('PUTs the body sub-resource and hands back the server’s copy', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const request = vi.fn<(input: RequestInfo | URL, init?: RequestInit) => Promise<Response>>().mockResolvedValue(json({ message: edited }));
    vi.stubGlobal('fetch', request);
    expect(await editMessage('red team', 42, 'hello')).toEqual({ ok: true, message: edited });
    const [path, init] = request.mock.calls[0] ?? [];
    expect(path).toBe('/v2/channels/red%20team/messages/42/body');
    expect(init?.method).toBe('PUT');
    expect(init?.body).toBe(JSON.stringify({ body: 'hello' }));
  });

  it('ends a channel edit at the request deadline even if its answer never comes', async () => {
    await signedInFrom(window.localStorage, memberToken);
    vi.useFakeTimers();
    try {
      const request = vi.fn<(_: RequestInfo | URL, init?: RequestInit) => Promise<Response>>(() => new Promise(() => undefined));
      vi.stubGlobal('fetch', request);
      const saving = editMessage('red', 42, 'hello');
      await vi.advanceTimersByTimeAsync(10_000);
      await expect(saving).resolves.toEqual({ ok: false, failure: 'network' });
      expect(request).toHaveBeenCalledOnce();
      expect(request.mock.calls[0]?.[1]?.signal?.aborted).toBe(true);
    } finally {
      vi.useRealTimers();
    }
  });

  it.each([
    ['a window closed', () => json({ code: 'message_edit_window_closed', message: 'too old' }, 409), { ok: false, failure: 'refused', code: 'message_edit_window_closed' }],
    ['a rate limit, with how long', () => json({ code: 'rate_limited', message: 'slow down', retry_after_seconds: 4 }, 429), { ok: false, failure: 'refused', code: 'rate_limited', retryAfter: 4 }],
    ['a refusal with no document', () => new Response('nope', { status: 400 }), { ok: false, failure: 'refused' }],
    ['a server error, which may come after the write', () => new Response('', { status: 502 }), { ok: false, failure: 'network' }],
    ['an answer that is not the schema', () => json({ message: { id: 42 } }), { ok: false, failure: 'network' }],
  ])('answers %s', async (_name, response, want) => {
    await signedInFrom(window.localStorage, memberToken);
    serve(response);
    expect(await editMessage('red', 42, 'hello')).toEqual(want);
  });

  it('reads the earlier versions, and passes a refusal’s code through', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const revisions = [{ revision: 1, body: 'helo', created_at: '2026-10-30T12:34:56.789Z' }, { revision: 2, body: 'hello', created_at: '2026-10-30T12:40:02.105Z' }];
    const calls = serve(() => json({ channel_id: 7, message_id: 42, revisions }));
    expect(await messageRevisions('red team', 42)).toEqual({ ok: true, value: revisions });
    expect(calls).toEqual([{ path: '/v2/channels/red%20team/messages/42/revisions', method: 'GET', auth: `Bearer ${memberToken}` }]);
    serve(() => json({ code: 'message_not_found', message: 'no' }, 404));
    expect(await messageRevisions('red', 42)).toEqual({ ok: false, failure: 'invalid', code: 'message_not_found' });
  });
});

// Issue #1000: a password change rotates the credential it is sent with, and
// the server revokes the old one as it answers. A call out with the old one
// meanwhile (a whoami after a socket the revocation closed, a ticket, a
// write) comes back 401 although the person is still signed in, with the
// new one: it is asked again with that, and the page is never signed out.
describe('a credential replaced while a call was out', () => {
  const rotatedToken = 'conch_member_rotated_secret';
  const at = '2026-10-31T12:00:00.000Z';
  const rotated = { credential: { id: 40, principal_id: 2, label: 'browser', created_at: at, renews: true }, token: rotatedToken, revoked: 1 };
  const changing = '/v1/password/mine';
  const probing = '/v1/channels/ops/voice?schema=conch.voice_presence.v3';
  const voicePresence = { schema: 'conch.voice_presence.v3', channel_id: 1, configured: false, available: false, rooms: [] };

  interface Later {
    readonly answer: Promise<Response>;
    readonly give: (res: Response) => void;
  }

  // later is an answer the test gives when it chooses.
  function later(): Later {
    let give: (res: Response) => void = () => undefined;
    const answer = new Promise<Response>((resolve) => {
      give = resolve;
    });
    return { answer, give };
  }

  const file = { schema: 'conch.file.v1', id: 17, channel_id: 4, uploader_id: 2, filename: 'a.png', media_type: 'image/png', size: 3, sha256: 'a'.repeat(64), created_at: at };
  const uploading = '/v2/channels/ops/files';
  const dmDownload = '/v1/dms/12/files/41/content';

  // A stand-in server whose password change rotates memberToken into
  // rotatedToken: once it has, the old one is refused (and the new one too,
  // once revokedRotated says so). A call put in held (by method, path and
  // credential) waits, once, for the answer the test gives. A change answers
  // the responses in before first, in turn.
  interface Server {
    readonly calls: Call[];
    readonly held: Map<string, Later>;
    readonly state: { revoked: boolean; revokedRotated: boolean; readonly before: Response[] };
  }

  async function signedInToChange(): Promise<Server> {
    await signedInFrom(window.localStorage, memberToken);
    const held = new Map<string, Later>();
    const state = { revoked: false, revokedRotated: false, before: [] as Response[] };
    const calls = serve((c) => {
      const name = `${c.method} ${c.path} ${c.auth ?? ''}`;
      const waiting = held.get(name);
      if (waiting !== undefined) {
        held.delete(name);
        return waiting.answer;
      }
      if (c.path === changing) {
        const first = state.before.shift();
        if (first !== undefined) return first;
        state.revoked = true;
        return json(rotated);
      }
      if (c.auth === `Bearer ${memberToken}` && state.revoked) return json({}, 401);
      if (c.auth === `Bearer ${rotatedToken}` && state.revokedRotated) return json({}, 401);
      if (![memberToken, rotatedToken, otherMemberToken].some((t) => c.auth === `Bearer ${t}`)) return json({}, 401);
      if (c.path === '/v1/whoami') return json(c.auth === `Bearer ${otherMemberToken}` ? otherMember : member);
      if (c.path === '/v1/ws-tickets') return json({ ticket: 'conch_wst_T', expires_at: at }, 201);
      if (c.path === probing) return json(voicePresence);
      if (c.path === '/v1/reauth') return json({ until: '2099-10-31T12:10:00.000Z' });
      if (c.path === uploading) return json(file, 201);
      if (c.path === '/v2/files/17' || c.path === dmDownload) return new Response(new Uint8Array([1, 2, 3]));
      return new Response(null, { status: 204 });
    });
    return { calls, held, state };
  }

  function holding(server: Server, method: string, path: string, token: string): Later {
    const waiting = later();
    server.held.set(`${method} ${path} Bearer ${token}`, waiting);
    return waiting;
  }

  async function sent(server: Server, path: string): Promise<void> {
    await vi.waitFor(() => {
      expect(server.calls.some((c) => c.path === path)).toBe(true);
    });
  }

  const auths = (server: Server, path: string) => server.calls.filter((c) => c.path === path).map((c) => c.auth);

  it('asks again with the new credential when the old one is refused after the change', async () => {
    const server = await signedInToChange();
    // A whoami goes out with the old credential, and is answered only after
    // the change has been kept.
    const old = holding(server, 'GET', '/v1/whoami', memberToken);
    const asking = whoAmI();
    await sent(server, '/v1/whoami');
    expect((await changePassword('the old one', 'a new one')).ok).toBe(true);
    expect(window.localStorage.getItem(key)).toBe(rotatedToken);
    old.give(json({}, 401));
    expect(await asking).toEqual({ ok: true, value: member });
    expect(auths(server, '/v1/whoami')).toEqual([`Bearer ${memberToken}`, `Bearer ${rotatedToken}`]);
    // Still signed in, as the new credential.
    expect(window.localStorage.getItem(key)).toBe(rotatedToken);
    expect(hasToken()).toBe(true);
    await whoAmI();
    expect(server.calls.at(-1)?.auth).toBe(`Bearer ${rotatedToken}`);
  });


  // Issue #1084: a socket opened while the change is out would ask for its
  // ticket with a credential about to be revoked, and be refused: a request
  // known to fail, which the browser logs as an error. It waits for the answer
  // instead, and asks once, with the new credential. A socket the revocation
  // closed with 1008 is told to its owner as lost, not refused, so the owner
  // asks nobody who it is with the old credential.
  it('holds the opening of a socket while the change is out, and a 1008 the change caused reaches its owner as lost', async () => {
    const server = await signedInToChange();
    const opened: { url: string; onclose: ((event: { code: number; reason?: string }) => void) | null }[] = [];
    vi.stubGlobal(
      'WebSocket',
      class {
        onopen: (() => void) | null = null;
        onmessage: (() => void) | null = null;
        onclose: ((event: { code: number; reason?: string }) => void) | null = null;
        constructor(readonly url: string) {
          opened.push(this);
        }
        close() {
          return undefined;
        }
      },
    );
    const closes: number[] = [];
    const events = { onOpen: () => undefined, onFrame: () => undefined, onClose: (code: number) => closes.push(code) };
    // A socket open from before the change.
    expect((await openSocket('ops', 0, events)).ok).toBe(true);
    const change = holding(server, 'PUT', changing, memberToken);
    const changed = changePassword('the old one', 'a new one');
    await sent(server, changing);
    const later = openSocket('ops', 0, events);
    await new Promise((r) => setTimeout(r, 20));
    // No ticket has been asked for, and no second socket opened.
    expect(auths(server, '/v1/ws-tickets')).toHaveLength(1);
    expect(opened).toHaveLength(1);
    // The revocation closes the first socket, 1008, before the answer is read.
    opened[0]?.onclose?.({ code: 1008, reason: revokedClose });
    change.give(json(rotated));
    expect((await changed).ok).toBe(true);
    expect((await later).ok).toBe(true);
    expect(auths(server, '/v1/ws-tickets')).toEqual([`Bearer ${memberToken}`, `Bearer ${rotatedToken}`]);
    expect(opened).toHaveLength(2);
    expect(closes).toEqual([1006]);
    // After the change a 1008 of the socket opened under the old credential is
    // still the change's, but one of the new credential's is a refusal.
    opened[0]?.onclose?.({ code: 1008, reason: revokedClose });
    opened[1]?.onclose?.({ code: 1008, reason: revokedClose });
    expect(closes).toEqual([1006, 1006, 1008]);
  });

  // Issue #2312: a DM read or retry made while the change is out would carry the
  // credential the change is about to revoke. It waits for the answer and is sent
  // with the one in force then.
  it('holds a DM request while the change is out and sends it with the new credential', async () => {
    const server = await signedInToChange();
    const change = holding(server, 'PUT', changing, memberToken);
    const changed = changePassword('the old one', 'a new one');
    await sent(server, changing);
    const read = dmTransport.read(dmRequest.call('dmSnapshot'), dmSnapshotV1, new AbortController().signal);
    await new Promise((r) => setTimeout(r, 20));
    expect(auths(server, '/v1/dms/snapshot')).toEqual([]);
    change.give(json(rotated));
    expect((await changed).ok).toBe(true);
    await read;
    expect(auths(server, '/v1/dms/snapshot')).toEqual([`Bearer ${rotatedToken}`]);
  });

  // Each DM transport call made while the change is out waits for the answer
  // and then goes out with the new credential.
  it.each([
    { kind: 'write', path: '/v1/dms/preferences', run: () => dmTransport.write(dmRequest.call('putDmPreferences'), { accept: 'everyone' }, new AbortController().signal) },
    { kind: 'upload', path: '/v1/dms/12/files', run: () => dmTransport.upload(dmRequest.call('uploadDmFile', { conversation: 12 }, 'filename=a.png'), 'image/png', new Blob(['x']), new AbortController().signal) },
    { kind: 'download', path: dmDownload, run: () => dmTransport.download(dmRequest.call('dmFileBytes', { conversation: 12, file: 41 }), new AbortController().signal) },
  ])('holds a DM $kind while the change is out and sends it with the new credential', async ({ path, run }) => {
    const server = await signedInToChange();
    const change = holding(server, 'PUT', changing, memberToken);
    const changed = changePassword('the old one', 'a new one');
    await sent(server, changing);
    const asked = run();
    await new Promise((r) => setTimeout(r, 20));
    expect(auths(server, path)).toEqual([]);
    change.give(json(rotated));
    expect((await changed).ok).toBe(true);
    await asked;
    expect(auths(server, path)).toEqual([`Bearer ${rotatedToken}`]);
  });

  // The request belongs to the sign-in it started under: another person signed
  // in while it waited is never sent as.
  it('never sends a DM request that waited through a sign-out and another sign-in', async () => {
    const server = await signedInToChange();
    const change = holding(server, 'PUT', changing, memberToken);
    const changed = changePassword('the old one', 'a new one');
    await sent(server, changing);
    const asked = dmTransport.read(dmRequest.call('dmSnapshot'), dmSnapshotV1, new AbortController().signal);
    await new Promise((r) => setTimeout(r, 20));
    await signOut();
    expect((await signIn(otherMemberToken)).ok).toBe(true);
    change.give(json(rotated));
    await changed;
    // Let go by the sign-out, which left nobody signed in; the later sign-in is not its own.
    expect(await asked).toEqual({ ok: false, failure: 'unauthorized' });
    expect(auths(server, '/v1/dms/snapshot')).toEqual([]);
  });

  it('answers a DM request unauthorized, and sends nothing, when the sign-in ended while it waited', async () => {
    const server = await signedInToChange();
    const change = holding(server, 'PUT', changing, memberToken);
    const changed = changePassword('the old one', 'a new one');
    await sent(server, changing);
    const asked = dmTransport.read(dmRequest.call('dmSnapshot'), dmSnapshotV1, new AbortController().signal);
    await signOut();
    // Let go by the sign-out itself, not by the change's answer.
    expect(await asked).toEqual({ ok: false, failure: 'unauthorized' });
    change.give(json(rotated));
    await changed;
    expect(auths(server, '/v1/dms/snapshot')).toEqual([]);
  });

  it('stops waiting at once when the caller gives up, and sends nothing', async () => {
    const server = await signedInToChange();
    const change = holding(server, 'PUT', changing, memberToken);
    const changed = changePassword('the old one', 'a new one');
    await sent(server, changing);
    const caller = new AbortController();
    const asked = dmTransport.read(dmRequest.call('dmSnapshot'), dmSnapshotV1, caller.signal);
    const wrote = dmTransport.write(dmRequest.call('putDmPreferences'), { accept: 'everyone' }, caller.signal);
    caller.abort();
    // Answered while the change is still out.
    expect(await asked).toEqual({ ok: false, failure: 'network' });
    expect(await wrote).toEqual({ kind: 'unsent' });
    change.give(json(rotated));
    await changed;
    expect(auths(server, '/v1/dms/snapshot')).toEqual([]);
    expect(auths(server, '/v1/dms/preferences')).toEqual([]);
  });

  // The credential pinned meanwhile is another sign-in's, not a rotation of the
  // one the request started under: nothing is sent, and a message is told as not sent.
  it('does not send as another sign-in that took the place of the credential, and a send says it was not sent', async () => {
    const server = await signedInToChange();
    const change = holding(server, 'PUT', changing, memberToken);
    const changed = changePassword('the old one', 'a new one');
    await sent(server, changing);
    const read = dmTransport.read(dmRequest.call('dmSnapshot'), dmSnapshotV1, new AbortController().signal);
    const message = dmApi.send(12, { body: 'hello', client_nonce: 'n1' });
    await new Promise((r) => setTimeout(r, 20));
    await signedInFrom(window.localStorage, otherMemberToken);
    expect(await read).toEqual({ ok: false, failure: 'network' });
    expect(await message).toEqual({ ok: false, failure: 'not_sent' });
    const asked = vi.mocked(fetch).mock.calls.map(([input]) => (typeof input === 'string' ? input : ''));
    expect(asked.some((path) => path.startsWith('/v1/dms/'))).toBe(false);
    change.give(json(rotated));
    await changed;
  });

  it('sends a DM request with the credential it has when the change fails, and never waits past the bound when it does not answer', async () => {
    const failed = await signedInToChange();
    const change = holding(failed, 'PUT', changing, memberToken);
    const changed = changePassword('the old one', 'a new one');
    await sent(failed, changing);
    const asked = dmTransport.read(dmRequest.call('dmSnapshot'), dmSnapshotV1, new AbortController().signal);
    change.give(json({ code: 'forbidden', message: 'no' }, 403));
    await changed;
    await asked;
    expect(auths(failed, '/v1/dms/snapshot')).toEqual([`Bearer ${memberToken}`]);

    vi.useFakeTimers();
    try {
      const silent = await signedInToChange();
      holding(silent, 'PUT', changing, memberToken);
      void changePassword('the old one', 'a new one');
      await vi.advanceTimersByTimeAsync(0);
      const pending = dmTransport.read(dmRequest.call('dmSnapshot'), dmSnapshotV1, new AbortController().signal);
      await vi.advanceTimersByTimeAsync(31_000);
      await pending;
      expect(auths(silent, '/v1/dms/snapshot')).toEqual([`Bearer ${memberToken}`]);
    } finally {
      vi.useRealTimers();
    }
  });

  // The bound runs from the start of the change (#2317): a read made after it
  // has been out that long is not held again, and goes with the pinned credential.
  it('sends a DM read made 31 s into a password change that never answers', async () => {
    vi.useFakeTimers();
    try {
      const silent = await signedInToChange();
      holding(silent, 'PUT', changing, memberToken);
      void changePassword('the old one', 'a new one');
      await vi.advanceTimersByTimeAsync(31_000);
      const read = dmTransport.read(dmRequest.call('dmSnapshot'), dmSnapshotV1, new AbortController().signal);
      await vi.advanceTimersByTimeAsync(0);
      await read;
      expect(auths(silent, '/v1/dms/snapshot')).toEqual([`Bearer ${memberToken}`]);
    } finally {
      vi.useRealTimers();
    }
  });

  // Past the bound the request is sent with the credential pinned; if the
  // server had revoked it (the rotation committed, the answer not yet read), the
  // 401 is settled by the change's answer and sent again with the new one.
  it('sends again with the new credential when a request sent past the bound is refused', async () => {
    vi.useFakeTimers();
    try {
      const server = await signedInToChange();
      const change = holding(server, 'PUT', changing, memberToken);
      const changed = changePassword('the old one', 'a new one');
      await vi.advanceTimersByTimeAsync(31_000);
      server.state.revoked = true;
      const read = dmTransport.read(dmRequest.call('dmSnapshot'), dmSnapshotV1, new AbortController().signal);
      await vi.advanceTimersByTimeAsync(0);
      change.give(json(rotated));
      await vi.advanceTimersByTimeAsync(0);
      expect((await changed).ok).toBe(true);
      await read;
      expect(auths(server, '/v1/dms/snapshot')).toEqual([`Bearer ${memberToken}`, `Bearer ${rotatedToken}`]);
    } finally {
      vi.useRealTimers();
    }
  });

  function openVoice() {
    vi.stubGlobal('WebSocket', vi.fn(function () {
      return { close: vi.fn() };
    }));
    return openVoiceSocket('ops', { onOpen: vi.fn(), onFrame: vi.fn(), onClose: vi.fn() });
  }

  it('holds the voice presence probe until a password change answers', async () => {
    const server = await signedInToChange();
    const change = holding(server, 'PUT', changing, memberToken);
    const changed = changePassword('the old one', 'a new one');
    await sent(server, changing);
    const opening = openVoice();
    await new Promise((resolve) => setTimeout(resolve, 0));
    const probesWhileHeld = auths(server, probing);

    change.give(json(rotated));
    expect((await changed).ok).toBe(true);
    expect((await opening).ok).toBe(true);
    expect(probesWhileHeld).toEqual([]);
    expect(auths(server, probing)).toEqual([`Bearer ${rotatedToken}`]);
  });

  it('holds the voice ticket when a password change starts during the presence probe', async () => {
    const server = await signedInToChange();
    const probe = holding(server, 'GET', probing, memberToken);
    const opening = openVoice();
    await sent(server, probing);
    const change = holding(server, 'PUT', changing, memberToken);
    const changed = changePassword('the old one', 'a new one');
    await sent(server, changing);
    probe.give(json(voicePresence));
    await new Promise((resolve) => setTimeout(resolve, 0));
    const ticketsWhileHeld = auths(server, '/v1/ws-tickets');

    change.give(json(rotated));
    expect((await changed).ok).toBe(true);
    expect((await opening).ok).toBe(true);
    expect(ticketsWhileHeld).toEqual([]);
    expect(auths(server, '/v1/ws-tickets')).toEqual([`Bearer ${rotatedToken}`]);
  });

  // A 1008 that means something else (the channel lost, the session ended)
  // keeps its reason while a change is out, failed or unanswered: the owner
  // acts on it.
  describe('a close that is not the credential revoked', () => {
    async function openedWithChange(held: 'failed' | 'unanswered') {
      const server = await signedInToChange();
      const sockets: { onclose: ((event: { code: number; reason?: string }) => void) | null }[] = [];
      vi.stubGlobal(
        'WebSocket',
        class {
          onopen: (() => void) | null = null;
          onmessage: (() => void) | null = null;
          onclose: ((event: { code: number; reason?: string }) => void) | null = null;
          constructor() {
            sockets.push(this);
          }
          close() {
            return undefined;
          }
        },
      );
      const closes: { code: number; reason?: string }[] = [];
      expect((await openSocket('ops', 0, { onOpen: () => undefined, onFrame: () => undefined, onClose: (code, reason) => closes.push({ code, reason }) })).ok).toBe(true);
      const change = holding(server, 'PUT', changing, memberToken);
      const changed = changePassword('the old one', 'a new one');
      await sent(server, changing);
      if (held === 'failed') change.give(json({ code: 'auth_failed', message: 'no' }, 403));
      return { sockets, closes, change, changed };
    }

    it.each(['failed', 'unanswered'] as const)('reaches its owner with its reason during a write that %s', async (held) => {
      const { sockets, closes, change, changed } = await openedWithChange(held);
      if (held === 'failed') await changed;
      sockets[0]?.onclose?.({ code: 1008, reason: 'no longer a member of this channel' });
      sockets[0]?.onclose?.({ code: 1008, reason: 'session ended' });
      expect(closes).toEqual([
        { code: 1008, reason: 'no longer a member of this channel' },
        { code: 1008, reason: 'session ended' },
      ]);
      change.give(json(rotated));
      await changed;
    });
  });

  // A write that is not answered releases what waits for it at the deadline,
  // and tells its listeners it ended unreplaced; answered later with a new
  // credential, it tells them once more.
  it('drops an unanswered change at the deadline, and tells a late answer', async () => {
    const server = await signedInToChange();
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    try {
      const told: string[] = [];
      const stop = onCredentialReplacing((e) => {
        told.push(e.phase === 'begin' ? 'begin' : `end rotated=${String(e.rotated)} late=${String(e.late)}`);
      });
      vi.stubGlobal(
        'WebSocket',
        class {
          onopen: (() => void) | null = null;
          onmessage: (() => void) | null = null;
          onclose: (() => void) | null = null;
          close() {
            return undefined;
          }
        },
      );
      const change = holding(server, 'PUT', changing, memberToken);
      const changed = changePassword('the old one', 'a new one');
      await sent(server, changing);
      let opened = false;
      void openSocket('ops', 0, { onOpen: () => undefined, onFrame: () => undefined, onClose: () => undefined }).then(() => {
        opened = true;
      });
      await vi.advanceTimersByTimeAsync(29_000);
      expect(opened).toBe(false);
      expect(told).toEqual(['begin']);
      await vi.advanceTimersByTimeAsync(2_000);
      expect(opened).toBe(true);
      expect(told).toEqual(['begin', 'end rotated=false late=false']);
      change.give(json(rotated));
      await changed;
      expect(told).toEqual(['begin', 'end rotated=false late=false', 'end rotated=true late=true']);
      stop();
    } finally {
      vi.useRealTimers();
    }
  });

  it('tells a listener that a change begins before it is sent, and ends with whether the credential was replaced', async () => {
    const server = await signedInToChange();
    const told: string[] = [];
    const stop = onCredentialReplacing((event) => {
      told.push(event.phase === 'begin' ? `begin (calls so far: ${String(server.calls.length)})` : `end rotated=${String(event.rotated)}`);
    });
    expect((await changePassword('the old one', 'a new one')).ok).toBe(true);
    // A change the server refuses leaves the credential in force.
    server.state.before.push(json({ code: 'auth_failed', message: 'no' }, 403));
    expect((await changePassword('wrong', 'a new one')).ok).toBe(false);
    stop();
    await changePassword('the old one', 'again');
    expect(told).toEqual(['begin (calls so far: 0)', 'end rotated=true', 'begin (calls so far: 1)', 'end rotated=false']);
  });

  it('waits for the change when the old one is refused before its answer is read', async () => {
    const server = await signedInToChange();
    const change = holding(server, 'PUT', changing, memberToken);
    const changed = changePassword('the old one', 'a new one');
    await sent(server, changing);
    // The server has rotated, but its answer to the change is not read yet:
    // a socket it closed asks whoami with the old credential, refused.
    server.state.revoked = true;
    const asking = whoAmI();
    await sent(server, '/v1/whoami');
    change.give(json(rotated));
    expect((await changed).ok).toBe(true);
    expect(await asking).toEqual({ ok: true, value: member });
    expect(auths(server, '/v1/whoami')).toEqual([`Bearer ${memberToken}`, `Bearer ${rotatedToken}`]);
    expect(window.localStorage.getItem(key)).toBe(rotatedToken);
  });

  it('asks for a socket ticket again with the new credential', async () => {
    const server = await signedInToChange();
    vi.stubGlobal(
      'WebSocket',
      class {
        onopen = null;
        onmessage = null;
        onclose = null;
        close(): void {
          // Nothing to close.
        }
      },
    );
    const old = holding(server, 'POST', '/v1/ws-tickets', memberToken);
    const opening = openSocket('ops', 0, { onOpen: () => undefined, onFrame: () => undefined, onClose: () => undefined });
    await sent(server, '/v1/ws-tickets');
    expect((await changePassword('the old one', 'a new one')).ok).toBe(true);
    old.give(json({}, 401));
    expect((await opening).ok).toBe(true);
    expect(auths(server, '/v1/ws-tickets')).toEqual([`Bearer ${memberToken}`, `Bearer ${rotatedToken}`]);
    expect(window.localStorage.getItem(key)).toBe(rotatedToken);
  });

  it('sends a write again with the new credential, once', async () => {
    const server = await signedInToChange();
    const old = holding(server, 'DELETE', '/v1/credentials/mine/7', memberToken);
    const ending = endSignIn(7);
    await sent(server, '/v1/credentials/mine/7');
    expect((await changePassword('the old one', 'a new one')).ok).toBe(true);
    old.give(json({}, 401));
    expect(await ending).toEqual({ ok: true, value: null });
    expect(auths(server, '/v1/credentials/mine/7')).toEqual([`Bearer ${memberToken}`, `Bearer ${rotatedToken}`]);
  });

  it('still signs out on a 401 for the new credential', async () => {
    await signedInToChange();
    expect((await changePassword('the old one', 'a new one')).ok).toBe(true);
    serve(() => json({}, 401));
    expect(await whoAmI()).toEqual({ ok: false, failure: 'unauthorized' });
    expect(window.localStorage.getItem(key)).toBeNull();
    expect(hasToken()).toBe(false);
  });

  it('still signs out on a 401 that waited for a change that replaced nothing', async () => {
    const server = await signedInToChange();
    // The credential was ended elsewhere: the change is refused too, so the
    // 401 that waited for it signs out.
    const change = holding(server, 'PUT', changing, memberToken);
    const changed = changePassword('the old one', 'a new one');
    await sent(server, changing);
    const old = holding(server, 'GET', '/v1/whoami', memberToken);
    const asking = whoAmI();
    await sent(server, '/v1/whoami');
    old.give(json({}, 401));
    change.give(json({}, 401));
    expect(await changed).toEqual({ ok: false, failure: 'unauthorized' });
    expect(await asking).toEqual({ ok: false, failure: 'unauthorized' });
    expect(window.localStorage.getItem(key)).toBeNull();
    expect(auths(server, '/v1/whoami')).toHaveLength(1);
  });

  // A guest's Create an account revokes the guest credential in the
  // transaction that makes the member: the same person, under a new one.
  it('asks again as the member a call of the guest’s that the conversion refused', async () => {
    const guestToken = 'conch_guest_secret';
    const handle = 'guest-a7k4m2q9x3h5t8wz';
    const visit = { state: 'active', origin: 'address', handle, label: 'Pat', tag: 'a7k4', started_at: at, expires_at: '2099-10-22T12:00:00.000Z', idle_expires_at: '2099-10-21T14:00:00.000Z', can_convert: true };
    const guest = { id: 12, kind: 'human', name: handle, role: 'member', identity_class: 'guest', guest: visit };
    const made = { id: 12, kind: 'human', name: 'pat', role: 'member', identity_class: 'member' };
    const converted = { principal: { id: 12, kind: 'human', name: 'pat', created_at: at }, credential: { id: 31, principal_id: 12, label: 'browser', created_at: at, renews: true }, token: rotatedToken };
    window.sessionStorage.setItem(key, guestToken);
    let ended = false;
    const conversion = later();
    const calls = serve((c) => {
      if (c.path === '/v1/guest/convert') {
        ended = true;
        return conversion.answer;
      }
      if (c.path === '/v1/whoami' && c.auth === `Bearer ${guestToken}`) return ended ? json({}, 401) : json(guest);
      if (c.path === '/v1/whoami' && c.auth === `Bearer ${rotatedToken}`) return json(made);
      return json({}, 401);
    });
    expect((await restore()).ok).toBe(true);
    // The conversion has made the member, and a whoami of the guest's is
    // refused before the conversion's answer is read.
    const converting = convertGuest('pat', 'a password of hers');
    await vi.waitFor(() => {
      expect(ended).toBe(true);
    });
    const asking = whoAmI();
    await vi.waitFor(() => {
      expect(calls.filter((c) => c.path === '/v1/whoami')).toHaveLength(2);
    });
    conversion.give(json(converted));
    expect(await converting).toEqual({ ok: true });
    expect(await asking).toEqual({ ok: true, value: made });
    expect(calls.filter((c) => c.path === '/v1/whoami').map((c) => c.auth)).toEqual([`Bearer ${guestToken}`, `Bearer ${guestToken}`, `Bearer ${rotatedToken}`]);
    expect(window.localStorage.getItem(key)).toBe(rotatedToken);
    expect(window.sessionStorage.getItem(key)).toBeNull();
  });

  it.each([
    { name: 'an upload', path: uploading, method: 'POST', run: () => uploadFile('ops', 'a.png', 'image/png', new Blob([new Uint8Array([1, 2, 3])]), new AbortController().signal), want: { ok: true, file } },
    { name: 'a download', path: '/v2/files/17', method: 'GET', run: () => fetchFileBytes(17), want: { ok: true, value: expect.any(Blob) as unknown } },
    { name: 'a DM download', path: dmDownload, method: 'GET', run: () => dmApi.fileBytes(12, 41), want: { ok: true, value: expect.any(Blob) as unknown } },
  ])('sends $name again with the new credential', async ({ path, method, run, want }) => {
    const server = await signedInToChange();
    const old = holding(server, method, path, memberToken);
    const running = run();
    await sent(server, path);
    expect((await changePassword('the old one', 'a new one')).ok).toBe(true);
    old.give(json({}, 401));
    expect(await running).toEqual(want);
    expect(auths(server, path)).toEqual([`Bearer ${memberToken}`, `Bearer ${rotatedToken}`]);
    expect(window.localStorage.getItem(key)).toBe(rotatedToken);
  });

  it('signs out when the call sent again is refused with the new credential too', async () => {
    const server = await signedInToChange();
    const old = holding(server, 'GET', '/v1/whoami', memberToken);
    const asking = whoAmI();
    await sent(server, '/v1/whoami');
    expect((await changePassword('the old one', 'a new one')).ok).toBe(true);
    server.state.revokedRotated = true;
    old.give(json({}, 401));
    expect(await asking).toEqual({ ok: false, failure: 'unauthorized' });
    expect(auths(server, '/v1/whoami')).toEqual([`Bearer ${memberToken}`, `Bearer ${rotatedToken}`]);
    expect(window.localStorage.getItem(key)).toBeNull();
    expect(hasToken()).toBe(false);
  });

  // The identity claim: a 401 is sent again only as the same sign-in.
  it('never sends a call from before a rotation again as the next person, after a sign-out and a sign-in', async () => {
    const server = await signedInToChange();
    const old = holding(server, 'GET', '/v1/whoami', memberToken);
    const asking = whoAmI();
    await sent(server, '/v1/whoami');
    expect((await changePassword('the old one', 'a new one')).ok).toBe(true);
    expect(await signOut()).toBe(true);
    expect((await signIn(otherMemberToken)).ok).toBe(true);
    old.give(json({}, 401));
    expect(await asking).toEqual({ ok: false, failure: 'network' });
    expect(auths(server, '/v1/whoami')).toEqual([`Bearer ${memberToken}`, `Bearer ${otherMemberToken}`]);
    expect(window.localStorage.getItem(key)).toBe(otherMemberToken);
    await whoAmI();
    expect(server.calls.at(-1)?.auth).toBe(`Bearer ${otherMemberToken}`);
  });

  it('signs out, and sends nothing again, when another tab stored another credential after the rotation', async () => {
    const server = await signedInToChange();
    const old = holding(server, 'GET', '/v1/whoami', memberToken);
    const asking = whoAmI();
    await sent(server, '/v1/whoami');
    expect((await changePassword('the old one', 'a new one')).ok).toBe(true);
    window.localStorage.setItem(key, otherMemberToken);
    old.give(json({}, 401));
    expect(await asking).toEqual({ ok: false, failure: 'unauthorized' });
    expect(auths(server, '/v1/whoami')).toEqual([`Bearer ${memberToken}`]);
    // The other tab's credential is theirs: left alone.
    expect(window.localStorage.getItem(key)).toBe(otherMemberToken);
  });

  // The proof a change asks for is sent with the old credential while a
  // refused call waits for the change: it never waits for that call.
  it.each([
    { proof: 'given', answer: () => json({ until: '2099-10-31T12:10:00.000Z' }), changed: true, asked: { ok: true, value: member } },
    { proof: 'refused', answer: () => json({}, 401), changed: false, asked: { ok: false, failure: 'unauthorized' } },
  ])('settles a call that waited for a change whose proof was $proof', async ({ answer, changed, asked }) => {
    const server = await signedInToChange();
    server.state.before.push(json({ code: 'reauth_required', message: 'prove it' }, 403));
    onReauthRequired(async () => (await reauth('the old one')).ok);
    try {
      const proof = holding(server, 'POST', '/v1/reauth', memberToken);
      const writing = changePassword('the old one', 'a new one');
      await sent(server, '/v1/reauth');
      const old = holding(server, 'GET', '/v1/whoami', memberToken);
      const asking = whoAmI();
      await sent(server, '/v1/whoami');
      old.give(json({}, 401));
      proof.give(answer());
      expect((await writing).ok).toBe(changed);
      expect(await asking).toEqual(asked);
      expect(auths(server, changing)).toEqual(changed ? [`Bearer ${memberToken}`, `Bearer ${memberToken}`] : [`Bearer ${memberToken}`]);
      expect(window.localStorage.getItem(key)).toBe(changed ? rotatedToken : null);
    } finally {
      onReauthRequired(null);
    }
  });

  // A write that replaces the credential carries a proof made for the one
  // it was sent with: sent again with another, it would be a wrong password
  // counted against the person (security review of #1045).
  it.each([
    { name: 'a password change', method: 'PUT', write: () => changePassword('the old one', 'another new one') },
    { name: 'a first password', method: 'POST', write: () => setPassword('another new one', `conch_sil_${'E'.repeat(43)}`) },
  ])('never sends $name again with the credential that replaced its own', async ({ method, write }) => {
    const server = await signedInToChange();
    const first = holding(server, method, changing, memberToken);
    const writing = write();
    await sent(server, changing);
    // Another change, sent after it, rotates the credential first.
    expect((await changePassword('the old one', 'a new one')).ok).toBe(true);
    first.give(json({}, 401));
    expect(await writing).toEqual({ ok: false, failure: 'network' });
    expect(server.calls.filter((c) => c.path === changing).map((c) => [c.method, c.auth])).toEqual([
      [method, `Bearer ${memberToken}`],
      ['PUT', `Bearer ${memberToken}`],
    ]);
    expect(window.localStorage.getItem(key)).toBe(rotatedToken);
  });

  it('settles a 401 as it stands after waiting thirty seconds for a change that does not answer', async () => {
    const server = await signedInToChange();
    const change = holding(server, 'PUT', changing, memberToken);
    const changed = changePassword('the old one', 'a new one');
    await sent(server, changing);
    vi.useFakeTimers();
    try {
      server.state.revoked = true;
      let settled = false;
      const asking = whoAmI().finally(() => {
        settled = true;
      });
      await vi.waitFor(() => {
        expect(vi.getTimerCount()).toBe(1);
      });
      await vi.advanceTimersByTimeAsync(29_000);
      expect(settled).toBe(false);
      await vi.advanceTimersByTimeAsync(1_000);
      expect(await asking).toEqual({ ok: false, failure: 'unauthorized' });
      expect(window.localStorage.getItem(key)).toBeNull();
    } finally {
      vi.useRealTimers();
      change.give(json({}, 401));
      await changed;
    }
  });

  // A call from a sign-in that is over is never sent again as the one made
  // since, and its 401 does not sign that one out.
  it('neither signs out nor sends again as the next person a call from a sign-in that is over', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const old = later();
    const calls = serve((c) => {
      if (c.path === '/v1/whoami' && c.auth === `Bearer ${memberToken}`) return old.answer;
      if (c.path === '/v1/credentials/current') return new Response(null, { status: 204 });
      return whoami(c);
    });
    const asking = whoAmI();
    await vi.waitFor(() => {
      expect(calls.some((c) => c.path === '/v1/whoami')).toBe(true);
    });
    expect(await signOut()).toBe(true);
    expect((await signIn(otherMemberToken)).ok).toBe(true);
    old.give(json({}, 401));
    expect(await asking).toEqual({ ok: false, failure: 'network' });
    expect(window.localStorage.getItem(key)).toBe(otherMemberToken);
    expect(calls.filter((c) => c.path === '/v1/whoami').map((c) => c.auth)).toEqual([`Bearer ${memberToken}`, `Bearer ${otherMemberToken}`]);
    await whoAmI();
    expect(calls.at(-1)?.auth).toBe(`Bearer ${otherMemberToken}`);
  });
});

// Issue #1244: the microphone mode kept in this browser. Nothing kept, a value
// that is neither mode, and a storage that throws are all no choice (null), so
// the voice client starts in open microphone and shows no error.
describe('the voice mode kept in the browser', () => {
  it('reads nothing as no choice, and what was written back', () => {
    expect(readVoiceMode()).toBeNull();
    writeVoiceMode('ptt');
    expect(readVoiceMode()).toBe('ptt');
    writeVoiceMode('open');
    expect(readVoiceMode()).toBe('open');
  });

  it('reads anything else as no choice', () => {
    window.localStorage.setItem('conch.web.voice.mode.v1', 'loud');
    expect(readVoiceMode()).toBeNull();
  });

  it('is tolerated when the storage throws', () => {
    const refuse = () => {
      throw new Error('storage is off');
    };
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(refuse);
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(refuse);
    expect(readVoiceMode()).toBeNull();
    expect(() => { writeVoiceMode('ptt'); }).not.toThrow();
    vi.restoreAllMocks();
  });
});

describe('Hide non-video participants kept in the browser', () => {
  it('is off by default and reads back either choice', () => {
    expect(readHideNonVideo()).toBe(false);
    writeHideNonVideo(true);
    expect(readHideNonVideo()).toBe(true);
    writeHideNonVideo(false);
    expect(readHideNonVideo()).toBe(false);
  });

  it('reads anything but the on value as off', () => {
    window.localStorage.setItem('conch.web.voice.hide-non-video.v1', 'perhaps');
    expect(readHideNonVideo()).toBe(false);
  });

  it('is tolerated when the storage throws', () => {
    const refuse = () => {
      throw new Error('storage is off');
    };
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(refuse);
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(refuse);
    expect(readHideNonVideo()).toBe(false);
    expect(() => { writeHideNonVideo(true); }).not.toThrow();
    vi.restoreAllMocks();
  });
});

describe('Hide preview of your screen kept in the browser (#2864)', () => {
  it('is off by default and reads back either choice', () => {
    expect(readSharePreviewHidden()).toBe(false);
    writeSharePreviewHidden(true);
    expect(readSharePreviewHidden()).toBe(true);
    writeSharePreviewHidden(false);
    expect(readSharePreviewHidden()).toBe(false);
  });

  it('reads any other stored value as the default', () => {
    window.localStorage.setItem('conch.web.voice.share-preview-hidden.v1', 'perhaps');
    expect(readSharePreviewHidden()).toBe(false);
  });

  it('is tolerated when the storage throws', () => {
    const refuse = () => {
      throw new Error('storage is off');
    };
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(refuse);
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(refuse);
    expect(readSharePreviewHidden()).toBe(false);
    expect(() => { writeSharePreviewHidden(true); }).not.toThrow();
    vi.restoreAllMocks();
  });
});

describe('channelAuthors (design §13.5)', () => {
  const author = (id: number) => ({ principal_id: id, name: `p${String(id)}`, kind: 'human' });

  it('asks in batches of at most 100 ids, once each, and gathers the answers', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const ids = Array.from({ length: 250 }, (_, i) => i + 10);
    const asked: number[][] = [];
    serve((call) => {
      const wanted = new URL(call.path, 'http://x').searchParams.get('ids')?.split(',').map(Number) ?? [];
      asked.push(wanted);
      return json({ authors: wanted.map(author) });
    });
    const result = await channelAuthors('general', [...ids, ...ids.slice(0, 5)]);
    expect(asked.map((a) => a.length)).toEqual([100, 100, 50]);
    expect(result.ok && result.value.length).toBe(250);
  });

  it('puts the channel in the path as one segment', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const calls = serve(() => json({ authors: [] }));
    await channelAuthors('a/b c', [3]);
    expect(calls.map((c) => c.path)).toEqual(['/v1/channels/a%2Fb%20c/authors?ids=3']);
  });

  it('keeps only names for ids it asked, and skips a batch that did not answer', async () => {
    await signedInFrom(window.localStorage, memberToken);
    let n = 0;
    serve(() => (++n === 1 ? json({ authors: [author(10), author(999)] }) : json({ code: 'internal_error', message: 'x' }, 500)));
    const ids = Array.from({ length: 101 }, (_, i) => i + 10);
    const result = await channelAuthors('general', ids);
    expect(result).toEqual({ ok: true, value: [author(10)] });
  });

  it('refuses a body that is not the schema’s shape, naming nobody', async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => json({ authors: [{ principal_id: 'x', name: 1 }] }));
    expect(await channelAuthors('general', [3])).toEqual({ ok: true, value: [] });
  });

  it('is a failure on a 401, so the page signs out', async () => {
    await signedInFrom(window.localStorage, memberToken);
    serve(() => json({}, 401));
    expect(await channelAuthors('general', [3])).toEqual({ ok: false, failure: 'unauthorized' });
  });

  it('asks nothing for no ids', async () => {
    await signedInFrom(window.localStorage, memberToken);
    const calls = serve(() => json({ authors: [] }));
    expect(await channelAuthors('general', [])).toEqual({ ok: true, value: [] });
    expect(calls).toEqual([]);
  });
});

// The typing signal (issue #1829): who the draft is for, and never its text.
describe('sendTyping', () => {
  const whisper: { kind: 'principals'; principal_ids: number[] } = { kind: 'principals', principal_ids: [3, 5] };
  it.each<[string, Parameters<typeof api.sendTyping>[1], boolean, unknown]>([
    ['to the channel', {}, false, {}],
    ['to a whisper', { audience: whisper }, false, { audience: whisper }],
    ['in a thread, stopped', { threadRootId: 40 }, true, { thread_root_id: 40, stopped: true }],
  ])('says it %s', async (_what, draft, stopped, body) => {
    await signedInFrom(window.localStorage, memberToken);
    const asked: { path: string; body: unknown }[] = [];
    vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      asked.push({ path: input as string, body: JSON.parse(init?.body as string) });
      return Promise.resolve(new Response(null, { status: 204 }));
    }));
    expect(await api.sendTyping({ name: 'general', id: 7 }, draft, stopped)).toBe('ok');
    expect(asked).toEqual([{ path: '/v2/channels/general/typing?channel_id=7', body }]);
  });

  it.each([
    ['a 404 with no document', () => new Response('404 page not found', { status: 404 }), 'unsupported'],
    ['a 405', () => new Response('', { status: 405 }), 'unsupported'],
    ['a channel that is gone', () => json({ code: 'channel_not_found', message: 'no' }, 404), 'failed'],
    ['a refusal', () => json({ code: 'forbidden', message: 'no' }, 403), 'failed'],
    ['a rate limit', () => json({ code: 'rate_limited', message: 'no' }, 429), 'failed'],
    ['no answer', () => { throw new TypeError('offline'); }, 'failed'],
  ] as const)('%s is %s', async (_what, answer, want) => {
    await signedInFrom(window.localStorage, memberToken);
    vi.stubGlobal('fetch', vi.fn(() => new Promise<Response>((done) => { done(answer()); })));
    expect(await api.sendTyping('general', {}, false)).toBe(want);
  });
});

// A request that names a channel sends the id of the channel meant with the
// name when it is given one, always in the query: an older conchd refuses a
// body field it does not know, and ignores a query parameter (issue #3736).
describe('the id that goes with a channel name', () => {
  const none = new AbortController().signal;
  const calls: readonly (readonly [string, (channel: ChannelTarget) => Promise<unknown>])[] = [
    ['postMessage', (c) => api.postMessage(c, 'x')],
    ['sendTyping', (c) => api.sendTyping(c, {}, false)],
    ['editMessage', (c) => api.editMessage(c, 4, 'x')],
    ['moderate', (c) => api.moderate(c, 'removeOwnMessage', 4)],
    ['messageRevisions', (c) => api.messageRevisions(c, 4)],
    ['loadMessages', (c) => api.loadMessages(c, 9)],
    ['loadMessagesAfter', (c) => api.loadMessagesAfter(c, 9)],
    ['loadMessagesAscending', (c) => api.loadMessagesAscending(c, 9)],
    ['loadThread', (c) => api.loadThread(c, 4)],
    ['searchMessages', (c) => api.searchMessages(c, 'a&b')],
    ['loadChannelNotices', (c) => api.loadChannelNotices(c)],
    ['uploadFile', (c) => api.uploadFile(c, 'a b.png', 'image/png', new Blob(['x']), none)],
    ['markRead', (c) => api.markRead(c, 4)],
    ['readReactions', (c) => api.readReactions(c, [4])],
    ['listReactors', (c) => api.listReactors(c, 4, '👍')],
    ['writeReaction, set', (c) => api.writeReaction(c, 4, '👍', true)],
    ['writeReaction, removed', (c) => api.writeReaction(c, 4, '👍', false)],
    ['moderateReaction', (c) => api.moderateReaction(c, 4, 5, '👍')],
    ['moderateReaction, all', (c) => api.moderateReaction(c, 4, 5)],
    ['listMembers', (c) => api.listMembers(c)],
    ['channelAuthors', (c) => api.channelAuthors(c, [5])],
    ['listNets', (c) => api.listNets(c)],
    ['listSessionRuns', (c) => api.listSessionRuns(c, 3, 10)],
    ['listChannelRuns', (c) => api.listChannelRuns(c, 10)],
    ['listChannelBans', (c) => api.listChannelBans(c)],
    ['addChannelMember', (c) => api.addChannelMember(c, 'ada')],
    ['putChannelMember', (c) => api.putChannelMember(c, 5, {})],
    ['removeChannelMember', (c) => api.removeChannelMember(c, 5)],
    ['leaveChannel', (c) => api.leaveChannel(c)],
  ];
  it.each(calls)('%s sends it in the query, and nothing without it', async (_name, run) => {
    await signedInFrom(window.localStorage, memberToken);
    const asked: { url: URL; body: unknown }[] = [];
    vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      asked.push({ url: new URL(input as string, 'http://127.0.0.1'), body: init?.body });
      return Promise.resolve(json({ code: 'channel_mismatch', message: 'moved' }, 409));
    }));
    await run({ name: 'red team', id: 7 });
    await run('red team');
    expect(asked).toHaveLength(2);
    const [byId, byName] = asked;
    expect(byId?.url.searchParams.getAll('channel_id')).toEqual(['7']);
    expect(byName?.url.searchParams.has('channel_id')).toBe(false);
    expect(byId?.url.pathname).toBe(byName?.url.pathname);
    byId?.url.searchParams.delete('channel_id');
    expect(byId?.url.searchParams.toString()).toBe(byName?.url.searchParams.toString());
    expect(byId?.body).toEqual(byName?.body);
  });
});
