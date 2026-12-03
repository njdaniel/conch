// The screen companion (issue #1579, D4-02 of #772): main's holder of the
// p<id>.screen grant. A fake client and a fake voice service stand in for
// conchd and the helper, except in the canary test, which runs the real
// request executor with a bearer in its session and a fake fetch.
import { describe, expect, it } from 'vitest';

import { Client, type Exchange, type Send } from '../../main/api/client.ts';
import { invocable } from '../../main/api/service.ts';
import { Session } from '../../main/api/session.ts';
import { COMPANION_PASS_MS, COMPANION_REMOVE_TIMEOUT_MS, Companion, stillHeldBy, type CompanionClient } from '../../main/voice/companion.ts';
import type { CompanionEndReason, CompanionEvent, NativeVoiceHelper, NativeVoiceView } from '../../../web/src/platform/desktop/bridge.ts';
import { operations } from '../../../web/src/platform/operations.ts';
import type { VoiceCompanionResponseV1 } from '../../../web/src/schema/generated.ts';
import { readFixture } from './voice-support.ts';

const ANSWER = readFixture<VoiceCompanionResponseV1>('voice-companion-response-v1.json');

const helper: NativeVoiceHelper = { version: 2, phase: 'connected', capture: 'on', transmitting: false, muted: false, deafened: false, blocked: [], ptt: 'ready' };
const running = (over: Partial<NativeVoiceView> = {}, helperOver: Partial<NativeVoiceHelper> = {}): NativeVoiceView => ({
  status: 'running',
  generation: 3,
  channel: 'general',
  retryable: false,
  helper: { ...helper, ...helperOver },
  ...over,
});
const idle: NativeVoiceView = { status: 'idle', generation: 3, channel: null, retryable: false };

const ok = (body?: unknown): Exchange => ({ kind: 'answer', status: body === undefined ? 204 : 200, ok: true, ...(body === undefined ? {} : { body }) });
const refusal = (status: number, code?: string): Exchange => ({ kind: 'answer', status, ok: false, ...(code === undefined ? {} : { body: { code, message: 'no' } }) });

type Step = ['send', Send] | ['tell', number, CompanionEvent] | ['sleep', number];

interface Rig {
  readonly companion: Companion;
  readonly steps: Step[];
  readonly logs: string[];
  // What the fake conchd answers next, in order; a DELETE answers 204 unless
  // told otherwise.
  readonly answers: (Exchange | Promise<Exchange>)[];
  readonly removals: Exchange[];
  // The liveOrigin seen by each closeConnections call, and a failure to throw.
  readonly closes: (string | null)[];
  readonly closeFails: { value: boolean };
  // How many times the window's document was reloaded.
  readonly reloads: { count: number; throws: boolean; seen: [object | null, number][] };
  // The owned contents the rig reports, and what granted() was told.
  readonly contents: { value: object | null };
  readonly granted: [object | null, number][];
  readonly captureStops: [object | null, number][];
  readonly voice: { view: NativeVoiceView; set(view: NativeVoiceView): void };
  readonly document: { value: number };
  // The channel id main learned of the live share (the sound's channelId), and
  // a rename at the fake conchd: while `to` is set, a DELETE by any other name
  // answers 404 (with `code`), and the channel list is `list`.
  readonly id: { value: number | null; asked: number };
  readonly rename: { to: string | null; code: string; list: Exchange | null };
  client: CompanionClient | null;
  sends(): Send[];
}

const win = {};

function rig(view: NativeVoiceView = running(), share?: () => Promise<'no-portal' | 'not-wayland' | null>): Rig {
  const steps: Step[] = [];
  const logs: string[] = [];
  const answers: (Exchange | Promise<Exchange>)[] = [];
  const removals: Exchange[] = [];
  const listeners = new Set<(view: NativeVoiceView) => void>();
  const voice = {
    view,
    set(next: NativeVoiceView) {
      voice.view = next;
      for (const l of [...listeners]) l(next);
    },
  };
  const document = { value: 5 };
  const closes: (string | null)[] = [];
  const closeFails = { value: false };
  const reloads: Rig['reloads'] = { count: 0, throws: false, seen: [] };
  const contents: Rig['contents'] = { value: win };
  const granted: [object | null, number][] = [];
  const captureStops: [object | null, number][] = [];
  const id: Rig['id'] = { value: null, asked: 0 };
  const rename: Rig['rename'] = { to: null, code: 'channel_not_found', list: null };
  const client: CompanionClient = {
    send: (request) => {
      steps.push(['send', request]);
      if (request.op === 'listChannels' && rename.list !== null) return Promise.resolve(rename.list);
      if (request.op === 'voiceViewerEnd' && rename.to !== null && request.params?.['channel'] !== rename.to) return Promise.resolve(refusal(404, rename.code));
      if (request.op === 'voiceViewerEnd') return Promise.resolve(removals.shift() ?? ok());
      return Promise.resolve(answers.shift() ?? refusal(500));
    },
  };
  const r: Rig = {
    steps,
    logs,
    answers,
    removals,
    closes,
    closeFails,
    reloads,
    contents,
    granted,
    captureStops,
    voice,
    document,
    id,
    rename,
    client,
    sends: () => steps.flatMap((s) => (s[0] === 'send' ? [s[1]] : [])),
    companion: new Companion({
      locked: () => false,
      voice: {
        state: () => voice.view,
        subscribe: (l) => {
          listeners.add(l);
          return () => {
            listeners.delete(l);
          };
        },
      },
      client: () => r.client,
      document: () => document.value,
      channelId: () => {
        id.asked++;
        return id.value;
      },
      tell: (doc, event) => {
        steps.push(['tell', doc, event]);
      },
      log: (line) => logs.push(line),
      closeConnections: () => {
        closes.push(r.companion.liveOrigin());
        return closeFails.value ? Promise.reject(new Error('session gone')) : Promise.resolve();
      },
      contents: () => contents.value,
      granted: (c, d) => granted.push([c, d]),
      stopCapture: (c, d) => captureStops.push([c, d]),
      reload: (c, d) => {
        reloads.seen.push([c, d]);
        reloads.count++;
        if (reloads.throws) throw new Error('window gone');
      },
      ...(share === undefined ? {} : { share }),
      sleep: (ms) => {
        steps.push(['sleep', ms]);
        return Promise.resolve();
      },
    }),
  };
  return r;
}

const GRANT = { livekitUrl: ANSWER.livekit_url, token: ANSWER.token, identity: ANSWER.identity, expiresAt: ANSWER.expires_at };
const POST: Send = { op: 'voiceViewer', params: { channel: 'general' }, body: { publish: 'screen', subscribe: true } };
const DELETE: Send = { op: 'voiceViewerEnd', params: { channel: 'general' }, query: 'publish=screen', timeoutMs: COMPANION_REMOVE_TIMEOUT_MS };

async function live(r: Rig): Promise<void> {
  r.answers.push(ok(ANSWER));
  expect(await r.companion.grant({ channel: 'general' })).toEqual({ ok: true, grant: GRANT });
  r.steps.length = 0;
}

describe('the companion’s grant', () => {
  it.each<[string, NativeVoiceView]>([
    ['voice is idle', idle],
    ['voice is starting', { status: 'starting', generation: 3, channel: 'general', retryable: false }],
    ['voice is in another channel (browsing never gets a grant)', running({ channel: 'random' })],
    ['the helper is connecting', running({}, { phase: 'connecting' })],
    ['the helper is reconnecting', running({}, { phase: 'reconnecting' })],
    ['the helper is stopping', running({}, { phase: 'stopping' })],
    ['voice failed', { status: 'failed', generation: 3, channel: 'general', problem: 'exited', retryable: true }],
    ['voice ended', { ...running(), status: 'ended' }],
  ])('is refused, and calls nothing, when %s', async (_name, view) => {
    const r = rig(view);
    expect(await r.companion.grant({ channel: 'general' })).toEqual({ ok: false, error: 'not-in-voice' });
    expect(r.steps).toEqual([]);
    expect(r.companion.liveOrigin()).toBeNull();
  });

  it('is refused as ended, and calls nothing, while the screen is locked (issue #1588, S1)', async () => {
    let locked = true;
    const r = rig();
    const gated = new Companion({
      voice: { state: () => r.voice.view, subscribe: () => () => undefined },
      client: () => r.client,
      document: () => r.document.value,
      tell: () => undefined,
      log: (line) => r.logs.push(line),
      locked: () => locked,
    });
    expect(await gated.grant({ channel: 'general' })).toEqual({ ok: false, error: 'ended' });
    expect(r.steps).toEqual([]);
    expect(gated.liveOrigin()).toBeNull();
    // After unlock the person may ask again.
    locked = false;
    r.answers.push(ok(ANSWER));
    expect((await gated.grant({ channel: 'general' })).ok).toBe(true);
  });

  it('is refused as failed, and calls nothing, with no activation in force', async () => {
    const r = rig();
    r.client = null;
    expect(await r.companion.grant({ channel: 'general' })).toEqual({ ok: false, error: 'failed' });
    expect(r.steps).toEqual([]);
  });

  it('asks conchd once, as B2 (publish screen, subscribe), and hands back exactly the grant', async () => {
    const r = rig();
    r.answers.push(ok(ANSWER));
    const result = await r.companion.grant({ channel: 'general' });
    expect(r.sends()).toEqual([POST]);
    expect(result).toEqual({ ok: true, grant: GRANT });
    if (!result.ok) throw new Error('no grant');
    expect(Object.keys(result).sort()).toEqual(['grant', 'ok']);
    expect(Object.keys(result.grant).sort()).toEqual(['expiresAt', 'identity', 'livekitUrl', 'token']);
    // Never the room's name, the publish set or anything else of the answer.
    expect(JSON.stringify(result)).not.toContain(ANSWER.room);
    expect(r.companion.liveOrigin()).toBe('wss://voice.example');
    expect(r.logs).toEqual(['companion: issued']);
  });

  it('logs the page’s reason when the page ends the companion, and nothing when it gives none (issue #1992)', async () => {
    const r = rig();
    r.answers.push(ok(ANSWER));
    await r.companion.grant({ channel: 'general' });
    await r.companion.stop({ kind: 'connect-failed', detail: 'ConnectionError:WebSocket' });
    expect(r.logs.filter((l) => l.includes('the page ended'))).toEqual(['companion: the page ended it: connect-failed (ConnectionError:WebSocket)']);
    const quiet = rig();
    quiet.answers.push(ok(ANSWER));
    await quiet.companion.grant({ channel: 'general' });
    await quiet.companion.stop();
    expect(quiet.logs.filter((l) => l.includes('the page ended'))).toEqual([]);
  });

  it('asks once more after one pass when conchd has not seen p<id> yet, and then gives the grant', async () => {
    const r = rig();
    r.answers.push(refusal(409, 'voice_no_session'), ok(ANSWER));
    expect(await r.companion.grant({ channel: 'general' })).toEqual({ ok: true, grant: GRANT });
    expect(r.steps).toEqual([['send', POST], ['sleep', COMPANION_PASS_MS], ['send', POST]]);
    expect(COMPANION_PASS_MS).toBe(1_500);
  });

  it('answers not-yet after the second voice_no_session, and asks no third time', async () => {
    const r = rig();
    r.answers.push(refusal(409, 'voice_no_session'), refusal(409, 'voice_no_session'), ok(ANSWER));
    expect(await r.companion.grant({ channel: 'general' })).toEqual({ ok: false, error: 'not-yet' });
    expect(r.steps).toEqual([['send', POST], ['sleep', COMPANION_PASS_MS], ['send', POST]]);
    expect(r.companion.liveOrigin()).toBeNull();
  });

  it('does not ask again when voice ends during the pass', async () => {
    const r = rig();
    r.answers.push(refusal(409, 'voice_no_session'), ok(ANSWER));
    const result = r.companion.grant({ channel: 'general' });
    r.voice.set(idle);
    expect(await result).toEqual({ ok: false, error: 'ended' });
    expect(r.sends()).toEqual([POST]);
  });

  it('answers elsewhere for voice_companion_busy, once', async () => {
    const r = rig();
    r.answers.push(refusal(409, 'voice_companion_busy'));
    expect(await r.companion.grant({ channel: 'general' })).toEqual({ ok: false, error: 'elsewhere' });
    expect(r.sends()).toEqual([POST]);
  });

  it.each<[string, Exchange]>([
    ['403', refusal(403, 'voice_not_allowed')],
    ['404', refusal(404, 'channel_not_found')],
    ['409 archived', refusal(409, 'channel_archived')],
    ['503', refusal(503, 'voice_unavailable')],
    ['500 with no document', refusal(500)],
    ['no answer', { kind: 'none' }],
    ['a stale answer', { kind: 'none', reason: 'stale' }],
    ['a 401', { kind: 'unauthorized' }],
  ])('answers one typed error for %s, and never retries it', async (_name, answer) => {
    const r = rig();
    r.answers.push(answer, ok(ANSWER));
    expect(await r.companion.grant({ channel: 'general' })).toEqual({ ok: false, error: 'failed' });
    expect(r.sends()).toEqual([POST]);
    expect(r.companion.liveOrigin()).toBeNull();
  });

  it.each([
    ['a viewer’s grant', { ...ANSWER, publish: 'none' }],
    ['a publish-only grant', { ...ANSWER, subscribe: false }],
    ['another identity', { ...ANSWER, identity: 'p7' }],
    ['a viewer identity', { ...ANSWER, identity: 'p7.view' }],
    ['an empty token', { ...ANSWER, token: '' }],
    ['a URL that is not LiveKit’s', { ...ANSWER, livekit_url: 'ftp://voice.example' }],
    ['plain ws to a remote host', { ...ANSWER, livekit_url: 'ws://voice.example' }],
    ['a URL with user information', { ...ANSWER, livekit_url: 'wss://user:pw@voice.example' }],
    ['no URL', { ...ANSWER, livekit_url: 'not a url' }],
    ['a missing field', { ...ANSWER, expires_at: undefined }],
  ])('refuses %s as failed and removes the companion conchd issued', async (_name, body) => {
    const r = rig();
    r.answers.push(ok(body));
    expect(await r.companion.grant({ channel: 'general' })).toEqual({ ok: false, error: 'failed' });
    expect(r.sends()).toEqual([POST, DELETE]);
    expect(r.companion.liveOrigin()).toBeNull();
  });

  it('says beside the grant why Share is unavailable (#1580), and still gives the grant', async () => {
    for (const why of ['no-portal', 'not-wayland'] as const) {
      const r = rig(running(), () => Promise.resolve(why));
      r.answers.push(ok(ANSWER));
      expect(await r.companion.grant({ channel: 'general' })).toEqual({ ok: true, grant: GRANT, shareUnavailable: why });
      expect(r.companion.liveOrigin()).toBe('wss://voice.example');
    }
  });

  it('says nothing of Share when the portal answers, or when the probe throws it is "no-portal"', async () => {
    const yes = rig(running(), () => Promise.resolve(null));
    yes.answers.push(ok(ANSWER));
    expect(await yes.companion.grant({ channel: 'general' })).toEqual({ ok: true, grant: GRANT });
    const boom = rig(running(), () => Promise.reject(new Error('boom')));
    boom.answers.push(ok(ANSWER));
    expect(await boom.companion.grant({ channel: 'general' })).toEqual({ ok: true, grant: GRANT, shareUnavailable: 'no-portal' });
  });

  it('accepts plain ws to loopback, for development', async () => {
    const r = rig();
    r.answers.push(ok({ ...ANSWER, livekit_url: 'ws://127.0.0.1:7880' }));
    expect((await r.companion.grant({ channel: 'general' })).ok).toBe(true);
    expect(r.companion.liveOrigin()).toBe('ws://127.0.0.1:7880');
  });

  it('holds at most one: a second request while one is live is refused as conchd would, and calls nothing', async () => {
    const r = rig();
    await live(r);
    expect(await r.companion.grant({ channel: 'general' })).toEqual({ ok: false, error: 'elsewhere' });
    expect(r.steps).toEqual([]);
  });

  it('holds at most one: a second request while the first is in flight is refused, and calls nothing', async () => {
    const r = rig();
    let answer: (exchange: Exchange) => void = () => undefined;
    r.answers.push(new Promise<Exchange>((resolve) => (answer = resolve)));
    const first = r.companion.grant({ channel: 'general' });
    expect(await r.companion.grant({ channel: 'general' })).toEqual({ ok: false, error: 'elsewhere' });
    answer(ok(ANSWER));
    expect(await first).toEqual({ ok: true, grant: GRANT });
    expect(r.sends()).toEqual([POST]);
  });

  it('removes a grant that an end overtook while it was asked for, and hands it to nobody', async () => {
    const r = rig();
    let answer: (exchange: Exchange) => void = () => undefined;
    r.answers.push(new Promise<Exchange>((resolve) => (answer = resolve)));
    const first = r.companion.grant({ channel: 'general' });
    await r.companion.end('lock');
    answer(ok(ANSWER));
    expect(await first).toEqual({ ok: false, error: 'ended' });
    expect(r.sends()).toEqual([POST, DELETE]);
    expect(r.companion.liveOrigin()).toBeNull();
    // Nothing was live when the end came: nobody was told.
    expect(r.steps.filter((s) => s[0] === 'tell')).toEqual([]);
  });

  it('removes a grant whose voice ended while it was asked for', async () => {
    const r = rig();
    let answer: (exchange: Exchange) => void = () => undefined;
    r.answers.push(new Promise<Exchange>((resolve) => (answer = resolve)));
    const first = r.companion.grant({ channel: 'general' });
    r.voice.set(running({ generation: 4 }));
    answer(ok(ANSWER));
    expect(await first).toEqual({ ok: false, error: 'ended' });
    expect(r.sends()).toEqual([POST, DELETE]);
  });

  it('gives a new grant only on a new request: nothing is re-issued after an end', async () => {
    const r = rig();
    await live(r);
    r.voice.set(running({}, { phase: 'reconnecting', reason: 'room_deleted' }));
    r.voice.set(running());
    await Promise.resolve();
    expect(r.sends()).toEqual([DELETE]);
    expect(r.companion.liveOrigin()).toBeNull();
  });

  // The 'share' media hook (app.ts) clears the client before it ends the
  // companion, so a page that asks right after (a switch's or a sign-out's
  // click is still armed) gets nothing under the identity that is ending.
  it('refuses a grant asked for after the teardown hook’s end, with voice still running, and sends nothing', async () => {
    const r = rig();
    await live(r);
    r.client = null;
    expect(await r.companion.end('switch')).toBe(true);
    r.steps.length = 0;
    // The helper has not been stopped yet: the view is the same.
    expect(r.voice.view).toEqual(running());
    expect(await r.companion.grant({ channel: 'general' })).toEqual({ ok: false, error: 'failed' });
    expect(r.steps).toEqual([]);
    expect(r.companion.liveOrigin()).toBeNull();
  });

  it('removes as unused a grant in flight when the teardown hook clears the client, and holds nothing', async () => {
    const r = rig();
    let answer: (exchange: Exchange) => void = () => undefined;
    r.answers.push(new Promise<Exchange>((resolve) => (answer = resolve)));
    const first = r.companion.grant({ channel: 'general' });
    // The client alone has changed (no end yet): that is enough.
    r.client = null;
    answer(ok(ANSWER));
    expect(await first).toEqual({ ok: false, error: 'ended' });
    // The DELETE goes with the client that asked.
    expect(r.sends()).toEqual([POST, DELETE]);
    expect(r.logs).not.toContain('companion: issued');
    expect(r.companion.liveOrigin()).toBeNull();
  });

  it('ends a companion of an activation no longer in force before asking for the next', async () => {
    const r = rig();
    await live(r);
    const old = r.steps;
    const next: Step[] = [];
    r.client = {
      send: (request) => {
        next.push(['send', request]);
        return Promise.resolve(ok(ANSWER));
      },
    };
    expect((await r.companion.grant({ channel: 'general' })).ok).toBe(true);
    expect(old).toEqual([['tell', 5, { type: 'end', reason: 'switch' }], ['send', DELETE]]);
    expect(next).toEqual([['send', POST]]);
  });
});

describe('the companion’s change signal (the tray follows it)', () => {
  it('fires when a companion becomes live, ends, and is stopped, and not for a refusal', async () => {
    const r = rig();
    let n = 0;
    const off = r.companion.onChange(() => {
      n++;
    });
    r.answers.push(refusal(500));
    await r.companion.grant({ channel: 'general' });
    expect(n).toBe(0);
    r.answers.push(ok(ANSWER));
    await r.companion.grant({ channel: 'general' });
    expect(n).toBe(1);
    await r.companion.end('leave');
    expect(n).toBe(2);
    r.answers.push(ok(ANSWER));
    await r.companion.grant({ channel: 'general' });
    await r.companion.stop();
    expect(n).toBe(4);
    // Nothing held: an end or stop signals nothing.
    await r.companion.end('leave');
    await r.companion.stop();
    expect(n).toBe(4);
    off();
    r.answers.push(ok(ANSWER));
    await r.companion.grant({ channel: 'general' });
    expect(n).toBe(4);
  });

  it('a listener that throws does not break the companion', async () => {
    const r = rig();
    r.companion.onChange(() => {
      throw new Error('x');
    });
    r.answers.push(ok(ANSWER));
    expect((await r.companion.grant({ channel: 'general' })).ok).toBe(true);
  });
});

// A rename of the channel during a share or a watch (issue #1881): conchd
// answers 404 to the old name. The companion's own DELETE follows the channel
// by the id main learned, never the page's, or stays as it was.
describe('the channel id of the grant (issue #1883)', () => {
  it.each<[string, number | undefined, number | null]>([
    ['7', 7, 7],
    ['0', 0, null],
    ['-1', -1, null],
    ['absent', undefined, null],
  ])('channel_id %s is held as %s', async (_n, sent, held) => {
    const r = rig();
    r.answers.push(ok({ ...ANSWER, ...(sent === undefined ? {} : { channel_id: sent }) }));
    expect(await r.companion.grant({ channel: 'general' })).toEqual({ ok: true, grant: GRANT });
    expect(r.companion.current()?.channelId).toBe(held);
  });

  // The generated validator refuses a non-integer, so such an answer is no
  // grant at all (and what it recorded is removed, as for any bad answer).
  it.each([1.5, 2 ** 53, '7'])('a non-integer channel_id (%s) is not a grant', async (sent) => {
    const r = rig();
    r.answers.push(ok({ ...ANSWER, channel_id: sent }));
    expect(await r.companion.grant({ channel: 'general' })).toEqual({ ok: false, error: 'failed' });
    expect(r.companion.current()).toBeNull();
  });
});

describe('the companion’s DELETE after a channel rename', () => {
  const list = (...channels: { id: number; name: string }[]): Exchange => ok({ channels: channels.map((c) => ({ ...c, created_at: '2026-01-01T00:00:00Z' })) });
  const deletes = (r: Rig): unknown[] => r.sends().filter((s) => s.op === 'voiceViewerEnd').map((s) => s.params?.['channel']);
  const lists = (r: Rig): number => r.sends().filter((s) => s.op === 'listChannels').length;
  const renamed = (r: Rig, to: string, id: number | null = 7): void => {
    r.id.value = id;
    r.rename.to = to;
    r.rename.list = list({ id: 7, name: to }, { id: 9, name: 'other' });
  };

  it.each<[string, (r: Rig) => Promise<unknown>]>([
    ['stop', (r) => r.companion.stop()],
    ['end', (r) => r.companion.end('lock')],
  ])('%s reaches the new name, found by the id', async (_n, end) => {
    const r = rig();
    await live(r);
    renamed(r, 'lounge');
    await end(r);
    expect(deletes(r)).toEqual(['general', 'lounge']);
    expect(lists(r)).toBe(1);
    expect(r.logs.filter((l) => l.includes('not confirmed'))).toEqual([]);
    expect(r.reloads.count).toBe(0);
  });

  it('reads the id once, at the end, never for an unused grant', async () => {
    const r = rig();
    const order: string[] = [];
    const gated = new Companion({
      voice: { state: () => r.voice.view, subscribe: () => () => undefined },
      client: () => r.client,
      document: () => r.document.value,
      tell: () => undefined,
      log: () => undefined,
      locked: () => false,
      channelId: () => {
        order.push('id');
        return 7;
      },
      soundEnded: () => {
        order.push('sound');
        return Promise.resolve();
      },
    });
    r.answers.push(ok(ANSWER));
    await gated.grant({ channel: 'general' });
    await gated.stop();
    expect(order).toEqual(['id', 'sound']);
  });

  it('the unused-grant cleanup of a grant with no id sends one DELETE by the held name', async () => {
    const r = rig();
    r.rename.to = 'lounge';
    r.rename.list = list({ id: 7, name: 'lounge' });
    r.id.value = 7;
    r.answers.push(ok(ANSWER));
    const p = r.companion.grant({ channel: 'general' });
    r.voice.set(idle);
    expect(await p).toEqual({ ok: false, error: 'ended' });
    expect(deletes(r)).toEqual(['general']);
    expect(lists(r)).toBe(0);
    expect(r.id.asked).toBe(0);
  });

  it('the unused-grant cleanup follows a rename by the grant’s id', async () => {
    const r = rig();
    r.rename.to = 'lounge';
    r.rename.list = list({ id: 7, name: 'lounge' });
    r.answers.push(ok({ ...ANSWER, channel_id: 7 }));
    const p = r.companion.grant({ channel: 'general' });
    r.voice.set(idle);
    expect(await p).toEqual({ ok: false, error: 'ended' });
    expect(deletes(r)).toEqual(['general', 'lounge']);
    expect(lists(r)).toBe(1);
    // The sound's id is only the fallback: never asked for an unused grant.
    expect(r.id.asked).toBe(0);
  });

  it('the grant’s id is used at the end, and the sound’s is not asked', async () => {
    const r = rig();
    r.answers.push(ok({ ...ANSWER, channel_id: 7 }));
    await r.companion.grant({ channel: 'general' });
    r.steps.length = 0;
    r.rename.to = 'lounge';
    r.rename.list = list({ id: 7, name: 'lounge' }, { id: 9, name: 'other' });
    r.id.value = 9;
    await r.companion.end('lock');
    expect(deletes(r)).toEqual(['general', 'lounge']);
    expect(r.id.asked).toBe(0);
  });

  it('a grant with an id: channel_mismatch follows the id and a missing id stays unconfirmed', async () => {
    const r = rig();
    r.answers.push(ok({ ...ANSWER, channel_id: 7 }));
    await r.companion.grant({ channel: 'general' });
    r.steps.length = 0;
    // The precondition refused the retaken name; the id is no longer listed.
    r.removals.push(refusal(409, 'channel_mismatch'));
    r.rename.list = list({ id: 9, name: 'general' });
    await r.companion.stop();
    expect(deletes(r)).toEqual(['general']);
    expect(r.logs).toContain('companion: the removal after stopped was not confirmed');
    expect(r.reloads.count).toBe(1);
  });

  it('sends the id on both DELETEs when a mismatch is followed', async () => {
    const r = rig();
    r.answers.push(ok({ ...ANSWER, channel_id: 7 }));
    await r.companion.grant({ channel: 'general' });
    r.removals.push(refusal(409, 'channel_mismatch'));
    r.rename.list = list({ id: 7, name: 'lounge' });
    await r.companion.stop();
    expect(deletes(r)).toEqual(['general', 'lounge']);
    expect(r.sends().filter((s) => s.op === 'voiceViewerEnd').map((s) => s.query)).toEqual(['publish=screen&channel_id=7', 'publish=screen&channel_id=7']);
    expect(r.reloads.count).toBe(0);
  });

  it('a name retaken before the retry leaves removal unconfirmed', async () => {
    const r = rig();
    r.answers.push(ok({ ...ANSWER, channel_id: 7 }));
    await r.companion.grant({ channel: 'general' });
    r.removals.push(refusal(409, 'channel_mismatch'), refusal(409, 'channel_mismatch'));
    r.rename.list = list({ id: 7, name: 'lounge' });
    await r.companion.stop();
    expect(deletes(r)).toEqual(['general', 'lounge']);
    expect(lists(r)).toBe(1);
    expect(r.reloads.count).toBe(1);
  });

  it('a grant id proves the DELETE precondition is honored: no list read', async () => {
    const r = rig();
    r.answers.push(ok({ ...ANSWER, channel_id: 7 }));
    await r.companion.grant({ channel: 'general' });
    await r.companion.stop();
    expect(lists(r)).toBe(0);
    expect(r.sends().find((s) => s.op === 'voiceViewerEnd')?.query).toBe('publish=screen&channel_id=7');
    expect(r.reloads.count).toBe(0);
  });

  it('no id known: one DELETE by the held name, logged when it fails', async () => {
    const r = rig();
    await live(r);
    renamed(r, 'lounge', null);
    await r.companion.stop();
    expect(deletes(r)).toEqual(['general']);
    expect(lists(r)).toBe(0);
    expect(r.logs).toContain('companion: the removal after stopped was not confirmed');
    expect(r.reloads.count).toBe(1);
  });

  it('a name the client refuses is never sent', async () => {
    for (const name of ['50% off', 'dev/ops', 'a\\b']) {
      const r = rig();
      await live(r);
      renamed(r, name);
      await r.companion.stop();
      expect(deletes(r)).toEqual(['general']);
      expect(lists(r)).toBe(1);
      expect(r.logs).toContain('companion: the removal after stopped was not confirmed');
    }
  });

  it('an id missing from the list sends nothing more', async () => {
    const r = rig();
    await live(r);
    renamed(r, 'lounge');
    r.rename.list = list({ id: 9, name: 'other' });
    await r.companion.stop();
    expect(deletes(r)).toEqual(['general']);
  });

  it('a 404 without channel_not_found reads no list', async () => {
    const r = rig();
    await live(r);
    renamed(r, 'lounge');
    r.rename.code = 'not_found';
    await r.companion.stop();
    expect(deletes(r)).toEqual(['general']);
    expect(lists(r)).toBe(0);
  });

  it('a list that cannot be read leaves the one DELETE logged', async () => {
    const r = rig();
    await live(r);
    renamed(r, 'lounge');
    r.rename.list = { kind: 'none' };
    await r.companion.stop();
    expect(deletes(r)).toEqual(['general']);
    expect(r.logs).toContain('companion: the removal after stopped was not confirmed');
  });

  it('the retry is not repeated when the new name answers 404 again', async () => {
    const r = rig();
    await live(r);
    renamed(r, 'lounge');
    r.rename.to = 'elsewhere';
    await r.companion.stop();
    expect(deletes(r)).toEqual(['general', 'lounge']);
    expect(lists(r)).toBe(1);
  });

  it('with an id held, a 2xx by the old name for a channel that took it is not a confirmation: the DELETE follows the id', async () => {
    const r = rig();
    await live(r);
    // conchd answers 204 by "general", now another channel's; the share's
    // channel (7) is "lounge".
    r.id.value = 7;
    r.rename.list = list({ id: 7, name: 'lounge' }, { id: 9, name: 'general' });
    await r.companion.end('lock');
    expect(deletes(r)).toEqual(['general', 'lounge']);
    expect(lists(r)).toBe(1);
    expect(r.reloads.count).toBe(0);
  });

  it('with an id held, a 2xx by the held name stands when the id still has that name', async () => {
    const r = rig();
    await live(r);
    r.id.value = 7;
    r.rename.list = list({ id: 7, name: 'general' });
    await r.companion.stop();
    expect(deletes(r)).toEqual(['general']);
    expect(lists(r)).toBe(1);
    expect(r.logs.filter((l) => l.includes('not confirmed'))).toEqual([]);
    expect(r.reloads.count).toBe(0);
  });

  it('with an id held, a 2xx whose channel cannot be checked is not confirmed: the window reloads', async () => {
    for (const unread of [{ kind: 'none' } as Exchange, list({ id: 9, name: 'general' })]) {
      const r = rig();
      await live(r);
      r.id.value = 7;
      r.rename.list = unread;
      await r.companion.stop();
      expect(deletes(r)).toEqual(['general']);
      expect(r.logs).toContain('companion: the removal after stopped was not confirmed');
      expect(r.reloads.count).toBe(1);
    }
  });

  it('the first DELETE has the whole removal bound, and the list read and retry only what is left of it', async () => {
    const r = rig();
    await live(r);
    renamed(r, 'lounge');
    await r.companion.stop();
    const timeouts = r.sends().map((s) => s.timeoutMs);
    expect(timeouts[0]).toBe(COMPANION_REMOVE_TIMEOUT_MS);
    for (const t of timeouts.slice(1)) expect(t).toBeLessThanOrEqual(COMPANION_REMOVE_TIMEOUT_MS);
  });
});

describe('the companion’s end', () => {
  it('companionEnd sends the DELETE and forgets the record, and tells the page nothing (it asked)', async () => {
    const r = rig();
    await live(r);
    expect(await r.companion.stop()).toBe(true);
    expect(r.steps).toEqual([['send', DELETE]]);
    expect(r.companion.liveOrigin()).toBeNull();
    expect(await r.companion.stop()).toBe(false);
    expect(r.steps).toHaveLength(1);
  });

  const reasons: CompanionEndReason[] = ['leave', 'helper', 'renewal', 'sign-out', 'switch', 'quit', 'crash', 'reload', 'lock', 'suspend'];

  it.each(reasons)('ends on %s: tells the page that was given the grant, then sends the DELETE', async (reason) => {
    const r = rig();
    await live(r);
    // A later document is not the one told: the tell names the grant's.
    r.document.value = 9;
    expect(await r.companion.end(reason)).toBe(true);
    expect(r.steps).toEqual([['tell', 5, { type: 'end', reason }], ['send', DELETE]]);
    expect(r.companion.liveOrigin()).toBeNull();
    // Nothing is live: a second end tells nobody and calls nothing.
    expect(await r.companion.end(reason)).toBe(false);
    expect(r.steps).toHaveLength(2);
  });

  it('stops the held capture directly before the companion-end event', async () => {
    const r = rig();
    await live(r);
    r.document.value = 9;
    expect(await r.companion.end('leave')).toBe(true);
    expect(r.captureStops).toEqual([[win, 5]]);
    expect(r.steps[0]).toEqual(['tell', 5, { type: 'end', reason: 'leave' }]);
    await r.companion.end('leave');
    expect(r.captureStops).toHaveLength(1);
  });

  it.each(reasons)('closes the open connections on %s, after the record is forgotten', async (reason) => {
    const r = rig();
    await live(r);
    await r.companion.end(reason);
    expect(r.closes).toEqual([null]);
    await r.companion.end(reason);
    expect(r.closes).toHaveLength(1);
  });

  it('closes the open connections on the page’s own companionEnd too', async () => {
    const r = rig();
    await live(r);
    await r.companion.stop();
    expect(r.closes).toEqual([null]);
  });

  it('closes the open connections when the helper is lost', async () => {
    const r = rig();
    await live(r);
    r.voice.set(idle);
    await Promise.resolve();
    await Promise.resolve();
    expect(r.closes).toEqual([null]);
  });

  it('closes nothing when nothing is live, and still sends the DELETE when closing fails', async () => {
    const r = rig();
    expect(await r.companion.end('quit')).toBe(false);
    expect(r.closes).toEqual([]);
    await live(r);
    r.closeFails.value = true;
    expect(await r.companion.end('quit')).toBe(true);
    expect(r.steps).toEqual([['tell', 5, { type: 'end', reason: 'quit' }], ['send', DELETE]]);
    expect(r.logs.join('\n')).toContain('could not be closed');
  });

  it.each<CompanionEndReason>(['leave', 'helper', 'renewal', 'sign-out', 'switch', 'quit', 'crash', 'reload', 'lock', 'suspend'])(
    'tells main that it ended (to clear the share allowance), for %s, held or not',
    async (reason) => {
      let ended = 0;
      const client: CompanionClient = { send: (request) => Promise.resolve(request.op === 'voiceViewer' ? ok(ANSWER) : ok()) };
      const companion = new Companion({
        locked: () => false,
        voice: { state: () => running(), subscribe: () => () => undefined },
        client: () => client,
        document: () => 1,
        tell: () => undefined,
        ended: () => {
          ended++;
        },
        log: () => undefined,
      });
      // Nothing held: an end still clears (a cold Share armed it before any grant).
      expect(await companion.end(reason)).toBe(false);
      expect(ended).toBe(1);
      expect((await companion.grant({ channel: 'general' })).ok).toBe(true);
      expect(await companion.end(reason)).toBe(true);
      expect(ended).toBe(2);
      expect(await companion.stop()).toBe(false);
      expect(ended).toBe(3);
    },
  );

  it('still sends the DELETE when the page cannot be told', async () => {
    const steps: Send[] = [];
    const client: CompanionClient = {
      send: (request) => {
        steps.push(request);
        return Promise.resolve(request.op === 'voiceViewer' ? ok(ANSWER) : ok());
      },
    };
    const companion = new Companion({
      locked: () => false,
      voice: { state: () => running(), subscribe: () => () => undefined },
      client: () => client,
      document: () => 1,
      tell: () => {
        throw new Error('window gone');
      },
      log: () => undefined,
    });
    expect((await companion.grant({ channel: 'general' })).ok).toBe(true);
    expect(await companion.end('crash')).toBe(true);
    expect(steps).toEqual([POST, DELETE]);
  });

  it.each<[string, NativeVoiceView, CompanionEndReason]>([
    ['the view leaves running (stopping)', { ...running(), status: 'stopping' }, 'helper'],
    ['the view goes idle', idle, 'helper'],
    ['the helper is lost', { status: 'lost', generation: 3, channel: 'general', problem: 'exited', retryable: true }, 'helper'],
    ['a new helper generation', running({ generation: 4 }), 'helper'],
    ['another channel', running({ channel: 'random' }), 'helper'],
    ['the helper is stopping', running({}, { phase: 'stopping', reason: 'left' }), 'helper'],
    ['the helper lost its connection', running({}, { phase: 'reconnecting', reason: 'connection_lost' }), 'helper'],
    ['the helper connects anew', running({}, { phase: 'connecting' }), 'helper'],
    ['conchd renewed the room', running({}, { phase: 'reconnecting', reason: 'room_deleted' }), 'renewal'],
  ])('ends on its own when %s', async (_name, view, reason) => {
    const r = rig();
    await live(r);
    r.voice.set(view);
    await Promise.resolve();
    expect(r.steps).toEqual([['tell', 5, { type: 'end', reason }], ['send', DELETE]]);
    expect(r.companion.liveOrigin()).toBeNull();
  });

  it('stays through the SDK’s own resume of the helper’s connection, and through mute and deafen', async () => {
    const r = rig();
    await live(r);
    r.voice.set(running({}, { phase: 'reconnecting' }));
    r.voice.set(running({}, { muted: true, deafened: true }));
    r.voice.set(running());
    await Promise.resolve();
    expect(r.steps).toEqual([]);
    expect(r.companion.liveOrigin()).toBe('wss://voice.example');
  });

  it('logs a failed DELETE by its reason alone, and does not send it again', async () => {
    const r = rig();
    await live(r);
    r.logs.length = 0;
    r.removals.push(refusal(503, 'voice_unavailable'));
    await r.companion.end('leave');
    expect(r.sends()).toEqual([DELETE]);
    expect(r.logs).toEqual(['companion: the removal after leave was not confirmed', 'companion: the removal was not confirmed; reloading the window']);
    expect(r.reloads.count).toBe(1);
  });

  it('survives a client that throws, and logs it by reason', async () => {
    const r = rig();
    await live(r);
    r.logs.length = 0;
    const held = r.client;
    if (held === null) throw new Error('no client');
    const send = held.send.bind(held);
    held.send = (request) => (request.op === 'voiceViewerEnd' ? Promise.reject(new Error('boom')) : send(request));
    expect(await r.companion.end('quit')).toBe(true);
    expect(r.logs).toEqual(['companion: the removal after quit was not confirmed', 'companion: the removal was not confirmed; reloading the window']);
    expect(r.reloads.count).toBe(1);
  });

  describe('reloads the window when the removal is not confirmed (S2 of #1621: closeAllConnections leaves a live socket)', () => {
    const outcomes: [string, (r: Rig) => void, number][] = [
      ['confirmed', () => undefined, 0],
      ['refused by conchd', (r) => r.removals.push(refusal(503, 'voice_unavailable')), 1],
      ['no answer at all', (r) => r.removals.push({ kind: 'none' }), 1],
    ];
    it.each(outcomes)('an end whose DELETE is %s', async (_name, arrange, reloads) => {
      const r = rig();
      await live(r);
      arrange(r);
      await r.companion.end('helper');
      expect(r.reloads.count).toBe(reloads);
    });

    it.each(outcomes)('the page’s own companionEnd whose DELETE is %s', async (_name, arrange, reloads) => {
      const r = rig();
      await live(r);
      arrange(r);
      await r.companion.stop();
      expect(r.reloads.count).toBe(reloads);
    });

    it('reloads nothing when no companion was held, so no DELETE was sent', async () => {
      const r = rig();
      await r.companion.end('reload');
      await r.companion.stop();
      expect(r.reloads.count).toBe(0);
    });

    it('hands the reload the contents and the document that held the grant', async () => {
      const r = rig();
      await live(r);
      r.document.value = 9;
      r.contents.value = {};
      r.removals.push(refusal(503));
      await r.companion.end('leave');
      expect(r.reloads.seen).toEqual([[win, 5]]);
    });

    it.each<CompanionEndReason>(['reload', 'crash'])('reloads nothing for %s, even with the removal unconfirmed', async (reason) => {
      const r = rig();
      await live(r);
      r.removals.push(refusal(503));
      await r.companion.end(reason);
      expect(r.reloads.count).toBe(0);
    });

    it('tells the allowance the grant was issued, with the contents and the document', async () => {
      const r = rig();
      await live(r);
      expect(r.granted).toEqual([[win, 5]]);
    });

    it('survives a window that cannot be reloaded', async () => {
      const r = rig();
      await live(r);
      r.reloads.throws = true;
      r.removals.push(refusal(503));
      expect(await r.companion.end('leave')).toBe(true);
      expect(r.reloads.count).toBe(1);
    });
  });
});

describe('the bearer never leaves main (canary)', () => {
  const BEARER = 'conch_BEARER_canary_companion_do_not_print';

  it('hands back the grant alone, and no return value or log line carries the bearer or the room', async () => {
    const session = new Session();
    session.setOrigin('https://conch.example');
    session.adopt(BEARER);
    const seen: { url: string; method: string; authorization: string | null; body: string | null }[] = [];
    const fetch: typeof globalThis.fetch = (input, init) => {
      const headers = new Headers(init?.headers);
      seen.push({ url: typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, method: init?.method ?? 'GET', authorization: headers.get('authorization'), body: typeof init?.body === 'string' ? init.body : null });
      return Promise.resolve(
        init?.method === 'DELETE' ? new Response(null, { status: 204 }) : new Response(JSON.stringify(ANSWER), { status: 200, headers: { 'Content-Type': 'application/json' } }),
      );
    };
    const client = new Client({ fetch, session });
    const logs: string[] = [];
    const told: unknown[] = [];
    const companion = new Companion({
      locked: () => false,
      voice: { state: () => running(), subscribe: () => () => undefined },
      client: () => client,
      document: () => 1,
      tell: (_doc, event) => told.push(event),
      log: (line) => logs.push(line),
    });
    const result = await companion.grant({ channel: 'general' });
    const ended = await companion.end('leave');
    const stopped = await companion.stop();

    // The bearer was there, and went to conchd alone.
    expect(seen.map((s) => [s.method, s.url, s.authorization])).toEqual([
      ['POST', 'https://conch.example/v1/channels/general/voice/companion', `Bearer ${BEARER}`],
      ['DELETE', 'https://conch.example/v1/channels/general/voice/companion?publish=screen', `Bearer ${BEARER}`],
    ]);
    expect(JSON.parse(seen[0]?.body ?? 'null')).toEqual({ publish: 'screen', subscribe: true });

    expect(result).toEqual({ ok: true, grant: GRANT });
    if (!result.ok) throw new Error('no grant');
    expect(Object.keys(result.grant).sort()).toEqual(['expiresAt', 'identity', 'livekitUrl', 'token']);
    const everything = JSON.stringify([result, ended, stopped, told, companion.liveOrigin(), logs]);
    expect(everything).not.toContain(BEARER);
    expect(everything).not.toContain(ANSWER.room);
    for (const line of logs) {
      expect(line).not.toContain(BEARER);
      expect(line).not.toContain(ANSWER.token);
      expect(line).not.toContain('general');
      expect(line).not.toContain('voice.example');
    }
  });
});

describe('the route’s entry in the operation table', () => {
  it('stays renderer: false, so the page can never ask for a grant itself, nor end main’s companion behind its back', () => {
    expect(operations.voiceViewer.renderer).toBe(false);
    expect(invocable('voiceViewer')).toBe(false);
    // A DELETE from the page would leave main's record (and liveOrigin) in
    // place for a companion conchd had removed (security review of #1604).
    expect(operations.voiceViewerEnd.renderer).toBe(false);
    expect(invocable('voiceViewerEnd')).toBe(false);
    expect(operations.voiceViewer.method).toBe('POST');
    expect(operations.voiceViewer.path).toBe('/v1/channels/{channel}/voice/companion');
    expect(operations.voiceViewerEnd.method).toBe('DELETE');
    expect(operations.voiceViewerEnd.path).toBe('/v1/channels/{channel}/voice/companion');
  });
});

describe('stillHeldBy (S2 of #1621: the reload is for the window and document that held the grant)', () => {
  const held = { contents: win, document: 5 };
  it.each<[string, { contents: object | null; generation: number }, boolean]>([
    ['the same document of the same window', { contents: win, generation: 5 }, true],
    ['a profile switch: another window object', { contents: {}, generation: 5 }, false],
    ['a profile switch: no window', { contents: null, generation: 5 }, false],
    ['a document change in the same window', { contents: win, generation: 6 }, false],
  ])('%s', (_name, now, want) => {
    expect(stillHeldBy(now, held)).toBe(want);
  });

  it('a grant held with no contents is never reloaded', () => {
    expect(stillHeldBy({ contents: null, generation: 5 }, { contents: null, document: 5 })).toBe(false);
  });
});
