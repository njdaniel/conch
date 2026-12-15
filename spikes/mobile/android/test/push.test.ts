/// <reference types="node" />
// Notifications through UnifiedPush (#2866): the JavaScript side's decisions
// and sequences. The wake, the feed and the OS notification are native and
// tested in Kotlin (./gradlew pushCoreTest).
import test from 'node:test';
import assert from 'node:assert/strict';
import { ApiClient, type Fetch, type HttpInit, type Result } from '../src/app/client';
import { enablePreferences, offerFor, pushWords, readTap, stateLine, tapAudience, tapDestination, type Tap } from '../src/logic/push';
import { foregroundAction, keptIsOther, openTap, restoreCheck, signOutAll, turnOn, type NotificationsApi, type NotificationsNative } from '../src/app/notifications';
import { build } from '../src/logic/requests';
import type { ChannelV0, ListChannelsResponse, NotificationPreferencesV1, PushConfigV1, WhoAmIResponseV1 } from '../src/logic/schema/generated';

const vapid = 'B' + 'A'.repeat(86);
const config: PushConfigV1 = { transports: ['webpush'], vapid_public_key: vapid };
const prefsOff: NotificationPreferencesV1 = { policy: 'off', muted: [4, 9], preview: false, quiet_when_unreachable: true };

const ok = <T>(value: T): Result<T> => ({ ok: true, value });

test('offerFor: the server first, then the distributor, then the permission', () => {
  assert.deepEqual(offerFor(null, 1, 'granted'), { kind: 'unknown' });
  assert.deepEqual(offerFor({ transports: [] }, 1, 'granted'), { kind: 'server_off' });
  assert.deepEqual(offerFor({ transports: ['relay'] }, 1, 'granted'), { kind: 'server_off' });
  assert.deepEqual(offerFor({ transports: ['webpush'], vapid_public_key: 'short' }, 1, 'granted'), { kind: 'server_off' });
  assert.deepEqual(offerFor(config, 0, 'granted'), { kind: 'no_distributor' });
  assert.deepEqual(offerFor(config, 1, 'denied'), { kind: 'denied' });
  assert.deepEqual(offerFor(config, 1, 'never_ask_again'), { kind: 'denied' });
  assert.deepEqual(offerFor(config, 1, null), { kind: 'ready', vapid });
  assert.deepEqual(offerFor(config, 2, 'granted'), { kind: 'ready', vapid });
});

test('enablePreferences turns only off into mentions and keeps the rest', () => {
  assert.deepEqual(enablePreferences(prefsOff), { policy: 'mentions', muted: [4, 9], preview: false, quiet_when_unreachable: true });
  assert.equal(enablePreferences({ ...prefsOff, policy: 'all' }), null);
  assert.equal(enablePreferences({ ...prefsOff, policy: 'mentions' }), null);
});

test('the no-distributor line names ntfy and says the app works while open', () => {
  assert.match(pushWords.no_distributor, /ntfy/);
  assert.match(pushWords.no_distributor, /UnifiedPush/);
  assert.match(pushWords.no_distributor, /while it is open/);
  assert.equal(stateLine('failed', 'no_distributor'), pushWords.no_distributor);
  assert.equal(stateLine('failed', 'distributor_network'), pushWords.distributor_failed);
  assert.equal(stateLine('failed', 'push_endpoint_refused'), pushWords.refused);
  assert.equal(stateLine('on', null), pushWords.on);
});

// ---- turning on

const whoami = (id: number, name = 'sam', role: 'member' | 'operator' = 'member'): Result<WhoAmIResponseV1> => ok({ id, name, role } as WhoAmIResponseV1);

function fakeApi(over: Partial<NotificationsApi> = {}) {
  const puts: unknown[] = [];
  const api: NotificationsApi = {
    server: 'https://conch.example',
    secret: 'bearer-1',
    whoami: () => Promise.resolve(whoami(7)),
    pushConfig: () => Promise.resolve(ok(config)),
    notificationPreferences: () => Promise.resolve(ok(prefsOff)),
    putNotificationPreferences: (body) => {
      puts.push(body);
      return Promise.resolve(ok({ ...prefsOff, policy: body.policy }));
    },
    ...over,
  };
  return { api, puts };
}

function fakeNative(distributors = 1, answer = 'pending') {
  const enabled: unknown[][] = [];
  const native: NotificationsNative = {
    distributors: () => Promise.resolve(distributors),
    enable: (...args) => {
      enabled.push(args);
      return Promise.resolve(answer);
    },
  };
  return { native, enabled };
}

test('turnOn registers: policy to mentions, then the native registration with the VAPID key', async () => {
  const { api, puts } = fakeApi();
  const { native, enabled } = fakeNative();
  let asked = 0;
  const r = await turnOn(api, native, () => {
    asked++;
    return Promise.resolve('granted');
  });
  assert.deepEqual(r, { state: 'pending', line: pushWords.pending });
  assert.equal(asked, 1);
  assert.deepEqual(puts, [{ policy: 'mentions', muted: [4, 9], preview: false, quiet_when_unreachable: true }]);
  assert.deepEqual(enabled, [['https://conch.example', 'bearer-1', 7, 'sam', 'member', vapid, true]]);
});

test('turnOn refuses an operator, or an unknown role, from a fresh whoami: nothing asked, nothing kept', async () => {
  for (const who of [whoami(7, 'root', 'operator'), ok({ id: 7, name: 'x' } as WhoAmIResponseV1), { ok: false, failure: 'network' } as const]) {
    const { api, puts } = fakeApi({ whoami: () => Promise.resolve(who) });
    const { native, enabled } = fakeNative();
    let asked = 0;
    const r = await turnOn(api, native, () => {
      asked++;
      return Promise.resolve('granted');
    });
    assert.equal(r.state, 'failed');
    assert.equal(asked, 0);
    assert.equal(puts.length, 0);
    assert.equal(enabled.length, 0);
  }
  const op = fakeApi({ whoami: () => Promise.resolve(whoami(7, 'root', 'operator')) });
  assert.equal((await turnOn(op.api, fakeNative().native, () => Promise.resolve('granted'))).line, pushWords.operator);
});

test('turnOn reports the native role refusal as the operator line', async () => {
  const { api } = fakeApi();
  const { native } = fakeNative(1, 'refused_role');
  assert.deepEqual(await turnOn(api, native, () => Promise.resolve('granted')), { state: 'failed', line: pushWords.operator });
});

test('turnOn asks no permission and registers nothing when the server or the phone cannot', async () => {
  for (const [api, native, line] of [
    [fakeApi({ pushConfig: () => Promise.resolve(ok({ transports: [] })) }).api, fakeNative().native, pushWords.server_off],
    [fakeApi().api, fakeNative(0).native, pushWords.no_distributor],
  ] as const) {
    let asked = 0;
    const r = await turnOn(api, native, () => {
      asked++;
      return Promise.resolve('granted');
    });
    assert.deepEqual(r, { state: 'failed', line });
    assert.equal(asked, 0);
  }
});

test('turnOn with the permission denied registers nothing and says alerts stay in the app', async () => {
  const { api, puts } = fakeApi();
  const { native, enabled } = fakeNative();
  const r = await turnOn(api, native, () => Promise.resolve('denied'));
  assert.deepEqual(r, { state: 'failed', line: pushWords.denied });
  assert.equal(puts.length, 0);
  assert.equal(enabled.length, 0);
});

test('turnOn stops when the preference cannot be saved, or nobody is signed in', async () => {
  const failing = fakeApi({ putNotificationPreferences: () => Promise.resolve({ ok: false, failure: 'network' }) });
  const a = fakeNative();
  assert.equal((await turnOn(failing.api, a.native, () => Promise.resolve('granted'))).line, pushWords.preferences);
  assert.equal(a.enabled.length, 0);
  const signedOut = fakeApi({ secret: null });
  const b = fakeNative();
  assert.equal((await turnOn(signedOut.api, b.native, () => Promise.resolve('granted'))).state, 'failed');
  assert.equal(b.enabled.length, 0);
});

// ---- sign-out

test('signOutAll ends push with the live credential, then revokes it, and forgets the bearer last', async () => {
  const order: string[] = [];
  await signOutAll({
    tearDownMedia: () => {
      order.push('media');
      return Promise.resolve();
    },
    stopPeople: () => order.push('people'),
    endPush: () => {
      order.push('push');
      return Promise.resolve();
    },
    revoke: () => {
      order.push('revoke');
      return Promise.resolve();
    },
    forget: () => order.push('forget'),
  });
  assert.deepEqual(order, ['media', 'people', 'push', 'revoke', 'forget']);
});

test('signOutAll forgets the bearer even when unregistering and revoking fail', async () => {
  const order: string[] = [];
  await signOutAll({
    tearDownMedia: () => Promise.resolve(),
    stopPeople: () => undefined,
    endPush: () => Promise.reject(new Error('offline')),
    revoke: () => Promise.reject(new Error('offline')),
    forget: () => order.push('forget'),
  });
  assert.deepEqual(order, ['forget']);
});

test('signOutAll still ends push, revokes and forgets when media teardown throws', async () => {
  const order: string[] = [];
  await signOutAll({
    tearDownMedia: () => Promise.reject(new Error('livekit')),
    stopPeople: () => order.push('people'),
    endPush: () => {
      order.push('push');
      return Promise.resolve();
    },
    revoke: () => {
      order.push('revoke');
      return Promise.resolve();
    },
    forget: () => order.push('forget'),
  });
  assert.deepEqual(order, ['push', 'revoke', 'forget']);
  const order2: string[] = [];
  await signOutAll({
    tearDownMedia: () => Promise.resolve(),
    stopPeople: () => {
      throw new Error('people');
    },
    endPush: () => {
      order2.push('push');
      return Promise.resolve();
    },
    revoke: () => {
      order2.push('revoke');
      return Promise.resolve();
    },
    forget: () => order2.push('forget'),
  });
  assert.deepEqual(order2, ['push', 'revoke', 'forget']);
});

test('a kept sign-in from another server or account is ended at sign-in', () => {
  const kept = { origin: 'https://conch.example', principalId: 7 };
  assert.equal(keptIsOther(null, 'https://conch.example', 7), false);
  assert.equal(keptIsOther(kept, 'https://conch.example', 7), false);
  assert.equal(keptIsOther(kept, 'https://other.example', 7), true);
  assert.equal(keptIsOther(kept, 'https://conch.example', 8), true);
});

test('the client revokes the credential with DELETE /v1/credentials/current and the bearer in the header only', async () => {
  const calls: { url: string; init: HttpInit }[] = [];
  const fetch: Fetch = (url, init) => {
    calls.push({ url, init });
    return Promise.resolve({ status: 204, json: () => Promise.resolve(null) });
  };
  const api = new ApiClient({ fetch, onSignal: () => undefined });
  api.restore('https://conch.example/', 'secret-bearer');
  assert.equal(api.signedIn, true);
  await api.logout();
  assert.equal(calls[0]?.url, 'https://conch.example/v1/credentials/current');
  assert.equal(calls[0]?.init.method, 'DELETE');
  assert.equal(calls[0]?.init.headers.Authorization, 'Bearer secret-bearer');
  assert.equal(calls[0]?.url.includes('secret-bearer'), false);
  assert.deepEqual(build('putNotificationPreferences'), { method: 'PUT', url: '/v1/notifications/preferences' });
  assert.deepEqual(build('pushConfig'), { method: 'GET', url: '/v1/push/config' });
});

// ---- restore

test('a kept sign-in is used only when the server says it is still that person', () => {
  const kept = { principalId: 7, name: 'sam' };
  assert.deepEqual(restoreCheck(kept, whoami(7, 'sam2')), { kind: 'signed_in', id: 7, name: 'sam2' });
  assert.deepEqual(restoreCheck(kept, whoami(8)), { kind: 'signed_out' });
  assert.deepEqual(restoreCheck(kept, { ok: false, failure: 'unauthorized', status: 401 }), { kind: 'signed_out' });
  assert.deepEqual(restoreCheck(kept, { ok: false, failure: 'network' }), { kind: 'offline', id: 7, name: 'sam' });
});

test('a kept sign-in that is no longer a member is not restored and is ended', () => {
  const kept = { principalId: 7, name: 'sam' };
  assert.deepEqual(restoreCheck(kept, whoami(7, 'sam', 'operator')), { kind: 'not_member' });
  assert.deepEqual(restoreCheck(kept, ok({ id: 7, name: 'sam' } as WhoAmIResponseV1)), { kind: 'not_member' });
});

test('at the front, a fresh whoami decides: a member refreshes, anyone else disables', () => {
  assert.equal(foregroundAction(whoami(7)), 'refresh');
  assert.equal(foregroundAction(whoami(7, 'sam', 'operator')), 'disable');
  assert.equal(foregroundAction(ok({ id: 7, name: 'sam' } as WhoAmIResponseV1)), 'disable');
  assert.equal(foregroundAction({ ok: false, failure: 'network' }), 'none');
  assert.equal(foregroundAction({ ok: false, failure: 'unauthorized', status: 401 }), 'none');
});

// ---- taps

const tap: Tap = { origin: 'https://conch.example', principalId: 7, kind: 'channel', contextId: 3, messageId: 99 };
const channel = (id: number, name: string, archived = false): ChannelV0 => ({ id, name, created_at: '2026-12-14T10:00:00Z', ...(archived ? { archived_at: '2026-12-14T11:00:00Z' } : {}) });

test('readTap refuses anything malformed', () => {
  assert.deepEqual(readTap({ ...tap }), tap);
  for (const bad of [null, 'x', { ...tap, kind: 'call' }, { ...tap, contextId: 0 }, { ...tap, messageId: 1.5 }, { ...tap, principalId: -1 }, { ...tap, origin: '' }, { ...tap, origin: 7 }]) {
    assert.equal(readTap(bad), null, JSON.stringify(bad));
  }
});

test('a tap is opened only for the server and account signed in now', () => {
  assert.equal(tapAudience(tap, { origin: 'https://conch.example/', principalId: 7 }), 'mine');
  assert.equal(tapAudience(tap, { origin: 'HTTPS://CONCH.EXAMPLE', principalId: 7 }), 'mine');
  assert.equal(tapAudience(tap, { origin: 'https://other.example', principalId: 7 }), 'other');
  assert.equal(tapAudience(tap, { origin: 'https://conch.example', principalId: 8 }), 'other');
  assert.equal(tapAudience(tap, { origin: 'https://conch.example.evil', principalId: 7 }), 'other');
  assert.equal(tapAudience(tap, null), 'signed_out');
});

test('tapDestination: by id in the fresh channel list, never by a name from the notification', () => {
  const fresh = { kind: 'ok' as const, principalId: 7, channels: [channel(3, 'renamed'), channel(4, 'ops')] };
  assert.deepEqual(tapDestination(tap, fresh), { kind: 'channel', channel: channel(3, 'renamed') });
  assert.deepEqual(tapDestination(tap, { ...fresh, channels: [channel(4, 'ops')] }), { kind: 'channel_lost' });
  assert.deepEqual(tapDestination(tap, { ...fresh, channels: [channel(3, 'old', true)] }), { kind: 'channel_lost' });
  assert.deepEqual(tapDestination(tap, { ...fresh, principalId: 8 }), { kind: 'sign_in' });
  assert.deepEqual(tapDestination({ ...tap, kind: 'direct' }, fresh), { kind: 'direct' });
  assert.deepEqual(tapDestination(tap, { kind: 'unauthorized' }), { kind: 'sign_in' });
  assert.deepEqual(tapDestination(tap, { kind: 'failed' }), { kind: 'unreachable' });
});

function freshApi(who: Result<WhoAmIResponseV1>, channels: readonly ChannelV0[] | 'unauthorized') {
  const calls: string[] = [];
  return {
    calls,
    api: {
      whoami: () => {
        calls.push('whoami');
        return Promise.resolve(who);
      },
      channels: (): Promise<Result<ListChannelsResponse>> => {
        calls.push('channels');
        return Promise.resolve(channels === 'unauthorized' ? { ok: false, failure: 'unauthorized', status: 401 } : ok({ channels: [...channels] } as ListChannelsResponse));
      },
    },
  };
}

test('openTap asks the server afresh before opening, and asks nothing for another account', async () => {
  const mine = freshApi(whoami(7), [channel(3, 'ops')]);
  assert.deepEqual(await openTap(tap, { origin: 'https://conch.example', principalId: 7 }, mine.api), { kind: 'channel', channel: channel(3, 'ops') });
  assert.deepEqual(mine.calls, ['whoami', 'channels']);

  const other = freshApi(whoami(7), [channel(3, 'ops')]);
  assert.deepEqual(await openTap(tap, { origin: 'https://other.example', principalId: 7 }, other.api), { kind: 'discarded' });
  assert.deepEqual(other.calls, []);

  const nobody = freshApi(whoami(7), [channel(3, 'ops')]);
  assert.deepEqual(await openTap(tap, null, nobody.api), { kind: 'sign_in' });
  assert.deepEqual(nobody.calls, []);
});

test('openTap with a revoked credential or lost access opens nothing it should not', async () => {
  const revoked = freshApi({ ok: false, failure: 'unauthorized', status: 401 }, [channel(3, 'ops')]);
  assert.deepEqual(await openTap(tap, { origin: 'https://conch.example', principalId: 7 }, revoked.api), { kind: 'sign_in' });
  assert.deepEqual(revoked.calls, ['whoami']);
  const lost = freshApi(whoami(7), []);
  assert.deepEqual(await openTap(tap, { origin: 'https://conch.example', principalId: 7 }, lost.api), { kind: 'channel_lost' });
  const listRevoked = freshApi(whoami(7), 'unauthorized');
  assert.deepEqual(await openTap(tap, { origin: 'https://conch.example', principalId: 7 }, listRevoked.api), { kind: 'sign_in' });
});
