// The desktop's live feeds, as the client uses them: subscriptions of the
// bridge, with no ticket, and the client's own feed state machine on top.
import { afterEach, describe, expect, it, vi } from 'vitest';
import { openEventsSocket, openOccupancySocket, openPersonSocket, openSocket, openVoiceSocket, restore } from '../../api';
import { Feed, firstDelay, type Clock, type FeedStatus } from '../../state/feed';
import { parsePresence, sharers } from '../../voice/presence';
import type { ConchDesktopBridge, FeedHandlers, FeedRequest } from './bridge';
import { credentials, signedIn } from './credentials';
import { feedOf, sockets } from './sockets';

// The client under test runs on the desktop platform, as a desktop build's
// does (vite.config.ts aliases this module there).
vi.mock('#platform-selected', () => import('./index'));

interface Subscription {
  readonly feed: FeedRequest;
  readonly handlers: FeedHandlers;
  unsubscribed: number;
}

// A bridge whose only working functions are subscribe, whoami (for signIn)
// and the voice feed's presence probe. By default it answers as a server
// older than presence v3 does (400 invalid_request), so the client opens
// the v2 feed. Any other call (a ticket request above all) fails the test.
function install(supportsV3 = false): Subscription[] {
  const subscriptions: Subscription[] = [];
  const unexpected = (name: string) => () => Promise.reject(new Error(`unexpected bridge call: ${name}`));
  const bridge: ConchDesktopBridge = {
    serverAddress: unexpected('serverAddress'),
    request: (request) => {
      if (request.operation === 'whoami') {
        return Promise.resolve({ kind: 'reply', status: 200, body: { id: 2, kind: 'human', name: 'ada', role: 'member' } });
      }
      if (request.operation === 'voicePresence' && request.query === 'schema=conch.voice_presence.v3') {
        if (supportsV3) return Promise.resolve({ kind: 'reply', status: 200, body: fixture('voice-presence-v3') });
        return Promise.resolve({ kind: 'reply', status: 400, body: { code: 'invalid_request', message: 'schema must name a presence document this server serves, given once' } });
      }
      return Promise.reject(new Error(`unexpected bridge call: request ${request.operation}`));
    },
    subscribe: (feed, handlers) => {
      const sub: Subscription = { feed, handlers, unsubscribed: 0 };
      subscriptions.push(sub);
      return () => {
        sub.unsubscribed++;
      };
    },
    restore: unexpected('restore'),
    signInWithCredential: unexpected('signInWithCredential'),
    keepCredential: unexpected('keepCredential'),
    signInWithPassword: unexpected('signInWithPassword'),
    signInWithCode: unexpected('signInWithCode'),
    redeemInvite: unexpected('redeemInvite'),
    redeemInviteAsGuest: unexpected('redeemInviteAsGuest'),
    redeemSignInLink: unexpected('redeemSignInLink'),
    redeemSetupToken: unexpected('redeemSetupToken'),
    resetPassword: unexpected('resetPassword'),
    redeemRecoveryCode: unexpected('redeemRecoveryCode'),
    generateRecoveryCodes: unexpected('generateRecoveryCodes'),
    joinAsGuest: unexpected('joinAsGuest'),
    createAccount: unexpected('createAccount'),
    signOut: unexpected('signOut'),
    replaceCredential: unexpected('replaceCredential'),
    createMemberLink: unexpected('createMemberLink'),
    createSignInLink: unexpected('createSignInLink'),
    totpEnroll: unexpected('totpEnroll'),
    createPrincipalSignInLink: unexpected('createPrincipalSignInLink'),
    issueRecoveryResetLink: unexpected('issueRecoveryResetLink'),
    createPrincipalCredential: unexpected('createPrincipalCredential'),
    createHook: unexpected('createHook'),
    profiles: unexpected('profiles'),
    profileAdd: unexpected('profileAdd'),
    profileRename: unexpected('profileRename'),
    profileRemove: unexpected('profileRemove'),
    profileSwitch: unexpected('profileSwitch'),
    storageRetry: unexpected('storageRetry'),
    keyringQuit: unexpected('keyringQuit'),
    profileKeep: unexpected('profileKeep'),
    profilesRecover: unexpected('profilesRecover'),
    uploadFile: unexpected('uploadFile'),
    downloadFile: unexpected('downloadFile'),
    saveFile: unexpected('saveFile'),
    notify: unexpected('notify'),
    notifyClose: unexpected('notifyClose'),
    notificationSupported: () => false,
    onNotification: () => () => undefined,
  };
  Object.defineProperty(window, 'conchDesktop', { value: bridge, configurable: true, writable: true });
  return subscriptions;
}

// The voice feed probes presence first, which needs a session, as in the app,
// where it opens only after sign-in: the desktop's stand-in, pinned by restore.
async function signIn(): Promise<void> {
  signedIn(false);
  expect((await restore()).ok).toBe(true);
}

afterEach(() => {
  const held = credentials.read();
  if (held !== null) credentials.drop(held);
  Reflect.deleteProperty(window, 'conchDesktop');
});

const events = () => ({ onOpen: vi.fn(), onFrame: vi.fn(), onClose: vi.fn() });

// The Go golden fixtures, read by relative path as schema.test.ts reads them.
const fixtures = import.meta.glob<unknown>('../../../../pkg/schema/testdata/voice-presence-v*.json', { eager: true, import: 'default' });
const fixture = (name: string): unknown => {
  const found = Object.entries(fixtures).find(([path]) => path.endsWith(`/${name}.json`));
  if (found === undefined) throw new Error(`no fixture ${name}`);
  return found[1];
};

describe('the desktop feed request', () => {
  it('opens the signed-in person stream without channel parameters', async () => {
    const subscriptions = install();
    await signIn();
    const opened = await openPersonSocket(events());
    expect(opened.ok).toBe(true);
    expect(subscriptions.map(({ feed }) => feed)).toEqual([{ kind: 'person' }]);
    if (opened.ok) opened.value.close();
    expect(subscriptions[0]?.unsubscribed).toBe(1);
  });
  it.each<[Parameters<typeof feedOf>[0], Record<string, string>, FeedRequest | null]>([
    ['messagesSocket', { channel: 'general', after: '41', heartbeat: '1' }, { kind: 'messages', channel: 'general', after: 41 }],
    ['eventsSocket', { channel: 'general', session: '9' }, { kind: 'events', channel: 'general', session: 9 }],
    ['messagesSocket', { channel: 'general', channel_id: '7', after: '41', heartbeat: '1' }, { kind: 'messages', channel: 'general', channelId: 7, after: 41 }],
    ['eventsSocket', { channel: 'general', channel_id: '7', session: '9' }, { kind: 'events', channel: 'general', channelId: 7, session: 9 }],
    ['voiceSocket', { channel: 'general' }, { kind: 'voice', channel: 'general' }],
    ['voiceSocket', { channel: 'general', schema: 'conch.voice_presence.v3' }, { kind: 'voice', channel: 'general', schema: 'conch.voice_presence.v3' }],
    ['occupancySocket', {}, { kind: 'occupancy' }],
    ['wsTicket', {}, null],
    ['listMessages', { channel: 'general' }, null],
  ])('%s %j is %j', (id, query, wanted) => {
    expect(feedOf(id, query)).toEqual(wanted);
  });

  it('asks for no ticket: main opens the socket with the credential it holds', () => {
    expect(sockets.ticket).toBe(false);
  });
});

describe('a desktop feed connection', () => {
  it('reports the subscription’s open, frames and close as a WebSocket’s events', () => {
    const subs = install();
    const connection = sockets.open('occupancySocket', {});
    const seen: string[] = [];
    connection.onopen = (e) => seen.push(e.type);
    connection.onmessage = (e) => seen.push(String(e.data));
    connection.onclose = (e) => seen.push(`close ${String(e.code)} ${e.reason}`);
    const h = subs[0]?.handlers;
    h?.onOpen();
    h?.onFrame('{"schema":"x"}');
    h?.onClose(1013, 'the app fell behind');
    h?.onFrame('late');
    expect(seen).toEqual(['open', '{"schema":"x"}', 'close 1013 the app fell behind']);
  });

  it('ends the subscription once on close(), and reports nothing after', () => {
    const subs = install();
    const connection = sockets.open('voiceSocket', { channel: 'general' });
    const onmessage = vi.fn();
    connection.onmessage = onmessage;
    connection.close();
    connection.close();
    subs[0]?.handlers.onFrame('late');
    expect(subs[0]?.unsubscribed).toBe(1);
    expect(onmessage).not.toHaveBeenCalled();
  });

  it('throws, as a socket that cannot be made, without a bridge or for an operation that is not a feed', () => {
    expect(() => sockets.open('occupancySocket', {})).toThrow(TypeError);
    install();
    expect(() => sockets.open('listChannels', {})).toThrow(TypeError);
  });
});

describe('the client on the desktop', () => {
  it('opens each feed as a subscription with its parameters, and asks for no ticket', async () => {
    const subs = install();
    await signIn();
    for (const result of [
      await openSocket('general', 41, events()),
      await openEventsSocket('general', 9, events()),
      await openVoiceSocket('general', events()),
      await openOccupancySocket(events()),
    ]) {
      expect(result.ok).toBe(true);
    }
    expect(subs.map((s) => s.feed)).toEqual([
      { kind: 'messages', channel: 'general', after: 41 },
      { kind: 'events', channel: 'general', session: 9 },
      { kind: 'voice', channel: 'general' },
      { kind: 'occupancy' },
    ]);
  });

  // The voice feed is v2 presence (voice-multi-share.md §7.4: the desktop's
  // view is the web client's). The renderer names the channel alone; main
  // adds ?schema=conch.voice_presence.v2 (desktop/main/api/feeds.ts feedUrl,
  // tested there) and sends on what it validated as v2, which the page reads
  // as the browser does: every stream, so the roster is there and Join is not
  // held back.
  it('passes the v2 presence main sends to the page, which reads it; a v1 document is not one', async () => {
    const subs = install();
    await signIn();
    const frames: unknown[] = [];
    const result = await openVoiceSocket('general', { ...events(), onFrame: (data) => frames.push(data) });
    expect(result.ok).toBe(true);
    expect(subs[0]?.feed).toEqual({ kind: 'voice', channel: 'general' });
    subs[0]?.handlers.onOpen();
    const frame = JSON.stringify(fixture('voice-presence-v2'));
    subs[0]?.handlers.onFrame(frame);
    expect(frames).toEqual([frame]);
    const presence = parsePresence(frames[0]);
    expect(presence).not.toBeNull();
    expect(sharers(presence).length).toBeGreaterThan(1);
    expect(parsePresence(JSON.stringify(fixture('voice-presence-v1-sharing')))).toBeNull();
  });

  it('subscribes with the v3 schema after a successful desktop probe', async () => {
    const subs = install(true);
    await signIn();
    const handlers = events();
    const result = await openVoiceSocket('general', handlers);
    expect(result.ok).toBe(true);
    expect(subs.map(({ feed }) => feed)).toEqual([
      { kind: 'voice', channel: 'general', schema: 'conch.voice_presence.v3' },
    ]);
    const frame = JSON.stringify(fixture('voice-presence-v3'));
    subs[0]?.handlers.onOpen();
    subs[0]?.handlers.onFrame(frame);
    expect(handlers.onOpen).toHaveBeenCalledOnce();
    expect(handlers.onFrame).toHaveBeenCalledExactlyOnceWith(frame);
    expect(parsePresence(frame)?.schema).toBe('conch.voice_presence.v3');
    if (result.ok) result.value.close();
  });

  // The renderer's own reconnect, unchanged: main's 1013 (fell behind) is a
  // loss like any other, retried after the backoff from the newest id held;
  // a 1008 (the sign-in ended) is not retried.
  it('resubscribes after main closes a feed 1013, from the newest id, and stops at 1008', async () => {
    const subs = install();
    const timers: (() => void)[] = [];
    const delays: number[] = [];
    const clock: Clock = {
      setTimeout: (run, ms) => {
        if (ms === firstDelay || ms === firstDelay * 2) {
          delays.push(ms);
          timers.push(run);
        }
        return run;
      },
      clearTimeout: () => undefined,
    };
    const statuses: FeedStatus[] = [];
    let newest = 41;
    const feed = new Feed({ channel: 'general', open: openSocket, clock, after: () => newest, onFrame: () => undefined, onStatus: (s) => statuses.push(s) });
    feed.start();
    await vi.waitFor(() => {
      expect(subs).toHaveLength(1);
    });
    subs[0]?.handlers.onOpen();
    newest = 57;
    subs[0]?.handlers.onClose(1013, 'the app fell behind');
    expect(delays).toEqual([firstDelay]);
    timers.shift()?.();
    await vi.waitFor(() => {
      expect(subs).toHaveLength(2);
    });
    expect(subs[1]?.feed).toEqual({ kind: 'messages', channel: 'general', after: 57 });
    subs[1]?.handlers.onClose(1008, 'signed out');
    expect(statuses).toEqual(['connecting', 'open', 'waiting', 'connecting', 'denied']);
    feed.stop();
  });
});

it('opens the per-person feed without a channel or a browser ticket', () => {
  const subscriptions = install();
  const handle = sockets.open('personSocket', {});
  expect(subscriptions.map((sub) => sub.feed)).toEqual([{ kind: 'person' }]);
  handle.close();
  expect(subscriptions[0]?.unsubscribed).toBe(1);
});
