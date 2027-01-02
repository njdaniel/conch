/// <reference types="node" />
// Notifications through UnifiedPush (#2866): the JavaScript side's decisions
// and sequences. The wake, the feed and the OS notification are native and
// tested in Kotlin (./gradlew pushCoreTest).
import test from 'node:test';
import assert from 'node:assert/strict';
import { ApiClient, type Fetch, type HttpInit, type Result } from '../src/app/client';
import { enablePreferences, offerFor, pushWords, readTap, stateLine, tapAudience, tapDestination, type Session, type Tap } from '../src/logic/push';
import { foregroundAction, keptIsOther, openTap, restoreCheck, signOutAll, Taps, Teller, turnOn, type FreshApi, type NotificationsApi, type NotificationsNative, type TapOutcome, type TellPorts } from '../src/app/notifications';
import type { DmFailure, DmResult } from '../src/logic/dm';
import { build } from '../src/logic/requests';
import type { ChannelV0, DMConversationV1, ListBlocksResponseV1, ListChannelsResponse, NotificationPreferencesV1, PushConfigV1, WhoAmIResponseV1 } from '../src/logic/schema/generated';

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

const blocksOf = (...ids: number[]): DmResult<ListBlocksResponseV1> => ({
  ok: true,
  value: { blocks: ids.map((principal_id) => ({ principal_id, name: 'x', kind: 'human', created_at: '2026-12-14T10:00:00Z' })), limit: 1000 } as ListBlocksResponseV1,
});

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
    listBlocks: () => Promise.resolve(blocksOf(5, 9)),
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
  assert.deepEqual(enabled, [['https://conch.example', 'bearer-1', 7, 'sam', 'member', vapid, true, { preview: false, blocked: [5, 9] }]]);
});

test('turnOn hands over the preview switch as saved, and leaves out blocks it could not read (#3338)', async () => {
  const on = { ...prefsOff, preview: true };
  for (const [over, told] of [
    [{ notificationPreferences: () => Promise.resolve(ok({ ...on, policy: 'all' as const })) }, { preview: true, blocked: [5, 9] }],
    // What the save answers counts, not what was read before it.
    [{ putNotificationPreferences: () => Promise.resolve(ok(on)) }, { preview: true, blocked: [5, 9] }],
    [{ listBlocks: () => Promise.resolve({ ok: false, failure: 'network' } as const) }, { preview: false }],
  ] as const) {
    const { native, enabled } = fakeNative();
    await turnOn(fakeApi(over).api, native, () => Promise.resolve('granted'));
    assert.deepEqual(enabled[0]?.[7], told);
  }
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
  // A missed call's tap has no message (#3338).
  const { messageId: _message, ...call } = { ...tap, kind: 'direct' as const };
  assert.deepEqual(readTap(call), { ...call, messageId: null });
  for (const bad of [null, 'x', { ...tap, kind: 'call' }, { ...tap, contextId: 0 }, { ...tap, messageId: 1.5 }, { ...tap, messageId: null }, { ...tap, kind: 'direct', messageId: 1.5 }, { ...tap, principalId: -1 }, { ...tap, origin: '' }, { ...tap, origin: 7 }]) {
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
  assert.deepEqual(tapDestination(tap, { kind: 'unauthorized' }), { kind: 'sign_in' });
  assert.deepEqual(tapDestination(tap, { kind: 'failed' }), { kind: 'unreachable' });
});

const conversation = (id: number, state: DMConversationV1['state'] = 'open'): DMConversationV1 => ({
  schema: 'conch.dm_conversation.v1',
  id,
  participant_ids: [5, 7],
  peer_id: 5,
  peer_name: 'Grace',
  state,
  revision: 4,
  last_message_id: 99,
  last_read_id: 0,
  unread: 1,
});

function freshApi(who: Result<WhoAmIResponseV1>, channels: readonly ChannelV0[] | 'unauthorized', dm: DMConversationV1 | DmFailure = 'not_found') {
  const calls: string[] = [];
  const api: FreshApi = {
    whoami: () => {
      calls.push('whoami');
      return Promise.resolve(who);
    },
    channels: (): Promise<Result<ListChannelsResponse>> => {
      calls.push('channels');
      return Promise.resolve(channels === 'unauthorized' ? { ok: false, failure: 'unauthorized', status: 401 } : ok({ channels: [...channels] } as ListChannelsResponse));
    },
    getDm: (id) => {
      calls.push(`conversation ${id}`);
      return Promise.resolve(typeof dm === 'string' ? { ok: false, failure: dm } : { ok: true, value: dm });
    },
  };
  return { calls, api };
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

// ---- a direct message's tap, and a missed call's (#3338)

const mine: Session = { origin: 'https://conch.example', principalId: 7 };
const dmTap: Tap = { ...tap, kind: 'direct', contextId: 12 };
const callTap: Tap = { ...dmTap, messageId: null };

const answers: [string, Result<WhoAmIResponseV1>, DMConversationV1 | DmFailure, TapOutcome, string[]][] = [
  ['open', whoami(7), conversation(12), { kind: 'conversation', id: 12 }, ['whoami', 'conversation 12']],
  ['archived', whoami(7), conversation(12, 'archived'), { kind: 'conversation', id: 12 }, ['whoami', 'conversation 12']],
  ['hidden', whoami(7), conversation(12, 'hidden'), { kind: 'conversation_hidden' }, ['whoami', 'conversation 12']],
  ['gone', whoami(7), 'not_found', { kind: 'conversation_lost' }, ['whoami', 'conversation 12']],
  ['a sign-in someone else made', whoami(7), 'own_sign_in_required', { kind: 'conversation_lost' }, ['whoami', 'conversation 12']],
  ['another conversation in the answer', whoami(7), conversation(13), { kind: 'conversation_lost' }, ['whoami', 'conversation 12']],
  ['no answer about it', whoami(7), 'network', { kind: 'unreachable' }, ['whoami', 'conversation 12']],
  ['too many requests', whoami(7), 'rate_limited', { kind: 'unreachable' }, ['whoami', 'conversation 12']],
  ['revoked in between', whoami(7), 'unauthorized', { kind: 'sign_in' }, ['whoami', 'conversation 12']],
  ['no answer at all', { ok: false, failure: 'network' }, conversation(12), { kind: 'unreachable' }, ['whoami']],
  ['revoked', { ok: false, failure: 'unauthorized', status: 401 }, conversation(12), { kind: 'sign_in' }, ['whoami']],
  ['the sign-in is another person\'s now', whoami(8), conversation(12), { kind: 'sign_in' }, ['whoami']],
];
for (const [name, who, dm, outcome, calls] of answers) {
  test(`a tap for a conversation: ${name}`, async () => {
    for (const t of [dmTap, callTap]) {
      const fresh = freshApi(who, [], dm);
      assert.deepEqual(await openTap(t, mine, fresh.api), outcome);
      assert.deepEqual(fresh.calls, calls);
    }
  });
}

test('a tap for a conversation of another account or server asks nothing and opens nothing', async () => {
  for (const session of [{ ...mine, principalId: 8 }, { ...mine, origin: 'https://other.example' }]) {
    const fresh = freshApi(whoami(7), [], conversation(12));
    assert.deepEqual(await openTap(dmTap, session, fresh.api), { kind: 'discarded' });
    assert.deepEqual(fresh.calls, []);
  }
});

// A phone whose taps wait in the native module, and a server that answers when
// the test says so.
function tapping() {
  const waiting: Tap[] = [];
  const opened: TapOutcome[] = [];
  const held: (() => void)[] = [];
  const phone = { session: mine as Session | null, secret: 'one' as string | null };
  const taps = new Taps({
    take: () => Promise.resolve(waiting.shift() ?? null),
    session: () => phone.session,
    secret: () => phone.secret,
    api: {
      ...freshApi(whoami(7), []).api,
      getDm: (id) =>
        new Promise((resolve) => {
          held.push(() => {
            resolve({ ok: true, value: conversation(id) });
          });
        }),
    },
    open: (outcome) => opened.push(outcome),
  });
  return { taps, waiting, opened, held, phone };
}
const quiet = (): Promise<void> => new Promise((resolve) => setImmediate(resolve));

test('a tap that started the app waits until the kept sign-in is back', async () => {
  const { taps, waiting, opened, held, phone } = tapping();
  phone.session = null;
  phone.secret = null;
  waiting.push(dmTap);
  // The app comes to the front while the sign-in is still being restored.
  await taps.handle();
  assert.equal(waiting.length, 1);
  phone.session = mine;
  phone.secret = 'one';
  void taps.start();
  await quiet();
  held[0]?.();
  await quiet();
  assert.deepEqual(opened, [{ kind: 'conversation', id: 12 }]);
});

test('of two taps in quick succession the second is opened, whichever is answered first', async () => {
  for (const order of [
    [0, 1],
    [1, 0],
  ]) {
    const { taps, waiting, opened, held } = tapping();
    await taps.start();
    waiting.push(dmTap);
    void taps.handle();
    await quiet();
    waiting.push({ ...dmTap, contextId: 15 });
    void taps.handle();
    await quiet();
    for (const i of order) {
      held[i]?.();
      await quiet();
    }
    assert.deepEqual(opened, [{ kind: 'conversation', id: 15 }]);
  }
});

test('coming to the front with no tap waiting leaves the one under way alone', async () => {
  const { taps, waiting, opened, held } = tapping();
  await taps.start();
  waiting.push(dmTap);
  void taps.handle();
  void taps.handle();
  await quiet();
  held[0]?.();
  await quiet();
  assert.deepEqual(opened, [{ kind: 'conversation', id: 12 }]);
});

test('a tap answered after signing out, or in the next sign-in, opens nothing', async () => {
  for (const next of [null, 'two']) {
    const { taps, waiting, opened, held, phone } = tapping();
    await taps.start();
    waiting.push(dmTap);
    void taps.handle();
    await quiet();
    phone.secret = next;
    if (next === null) phone.session = null;
    held[0]?.();
    await quiet();
    assert.deepEqual(opened, []);
  }
});

test('taps, answers and sign-ins in any order: only the last tap of the sign-in in use is opened', async () => {
  for (let seed = 1; seed <= 300; seed++) {
    let n = seed * 7919;
    const pick = (of: number): number => {
      n = (n * 1103515245 + 12345) % 2147483648;
      return Math.floor((n / 2147483648) * of);
    };
    const { taps, waiting, opened, held, phone } = tapping();
    await taps.start();
    // What may be opened: the last tap, if it was made in this sign-in.
    let last: number | null = null;
    let conversationId = 100;
    for (let i = 0; i < 25; i++) {
      const before = opened.length;
      switch (pick(4)) {
        case 0:
          last = ++conversationId;
          waiting.push({ ...dmTap, contextId: last });
          void taps.handle();
          break;
        case 1:
          // Another account's: it replaces the one before, and opens nothing.
          last = null;
          waiting.push({ ...dmTap, principalId: 8 });
          void taps.handle();
          break;
        case 2:
          held.splice(pick(held.length), 1)[0]?.();
          break;
        case 3:
          if (pick(4) === 0) {
            phone.secret = `sign-in ${i}`;
            last = null;
          }
          break;
      }
      await quiet();
      for (const o of opened.slice(before)) if (o.kind !== 'discarded') assert.deepEqual(o, { kind: 'conversation', id: last }, `seed ${seed}`);
    }
  }
});

// ---- what the native side is told (#3338)

function telling(over: Partial<TellPorts> = {}) {
  const told: unknown[] = [];
  const phone = { secret: 'one' };
  const teller = new Teller({
    session: () => mine,
    secret: () => phone.secret,
    preferences: () => Promise.resolve(ok({ ...prefsOff, preview: true })),
    status: () => Promise.resolve({ state: 'on' }),
    tell: (...args) => {
      told.push(args);
      return Promise.resolve();
    },
    ...over,
  });
  return { teller, told, phone };
}

test('the blocked people are told once known, and again only when the list is read anew', () => {
  const { teller, told } = telling();
  teller.blocks({ loaded: false, blocked: new Set() });
  const none = { loaded: true, blocked: new Set<number>() };
  teller.blocks(none);
  teller.blocks({ ...none });
  teller.blocks({ loaded: true, blocked: new Set([5]) });
  assert.deepEqual(told, [
    ['https://conch.example', 7, { blocked: [] }],
    ['https://conch.example', 7, { blocked: [5] }],
  ]);
  const nobody = telling({ session: () => null });
  nobody.teller.blocks(none);
  assert.deepEqual(nobody.told, []);
});

test('a list the native side did not take is told again', async () => {
  let broken = true;
  const told: unknown[] = [];
  const { teller } = telling({
    tell: (...args) => {
      told.push(args);
      return broken ? Promise.reject(new Error('gone')) : Promise.resolve();
    },
  });
  const state = { loaded: true, blocked: new Set([5]) };
  teller.blocks(state);
  await quiet();
  broken = false;
  teller.blocks(state);
  await quiet();
  teller.blocks(state);
  assert.equal(told.length, 2);
});

test('the preview switch is told as the server has it, with notifications on, to the sign-in that asked', async () => {
  const on = telling();
  await on.teller.preview();
  assert.deepEqual(on.told, [['https://conch.example', 7, { preview: true }]]);
  let asked = 0;
  const off = telling({
    status: () => Promise.resolve({ state: 'off' }),
    preferences: () => {
      asked++;
      return Promise.resolve(ok(prefsOff));
    },
  });
  await off.teller.preview();
  assert.deepEqual([asked, off.told], [0, []]);
  const failed = telling({ preferences: () => Promise.resolve({ ok: false, failure: 'network' }) });
  await failed.teller.preview();
  assert.deepEqual(failed.told, []);
  const late = telling();
  const asking = late.teller.preview();
  late.phone.secret = 'two';
  await asking;
  assert.deepEqual(late.told, []);
});
