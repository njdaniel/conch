// The sharer's state machine against a stub room and a stub conchd: claim,
// busy, start, stop by each cause, and a share the server ended; and what the
// page says about sound for each browser. No SDK, no network, no device.
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { ShareClaimResult } from '../api';
import type { VoiceShareEnded, VoiceShareEndReason } from '../schema/voice';
import { FakeClock, settle } from './fakes';
import { browserFeatures, endedNote, othersShareNote, ownPageNote, pickCause, releaseWait, resumeLimit, ScreenShare, settleQuality, sharedNote, shortShareNote, soundNote, type Captured, type KeptScreen, type SettledQuality, type ShareFeatures, type ShareQuality, type ShareRoom, type ShareState } from './share';

interface Deferred<T> {
  readonly promise: Promise<T>;
  readonly resolve: (value: T) => void;
  readonly reject: (err: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve: (value: T) => void = () => undefined;
  let reject: (err: unknown) => void = () => undefined;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const granted: ShareClaimResult = { ok: true, value: { principal_id: 7, started_at: '2026-10-16T00:00:00.000Z', audio: true } };
const busy: ShareClaimResult = { ok: false, failure: 'invalid', status: 409, code: 'voice_share_full' };
const noSession: ShareClaimResult = { ok: false, failure: 'invalid', status: 409, code: 'voice_no_session' };
const staleClaim: ShareClaimResult = { ok: false, failure: 'invalid', status: 409, code: 'voice_share_stale' };
const olderConchd: ShareClaimResult = { ok: false, failure: 'invalid', status: 400, code: 'invalid_request' };
const unavailable: ShareClaimResult = { ok: false, failure: 'invalid', status: 503, code: 'voice_unavailable' };

function setup(claims: ShareClaimResult[] = []) {
  const calls: string[] = [];
  // The claim each release named, in order (issue #487).
  const released: string[] = [];
  const states: ShareState[] = [];
  const claimedQualities: (SettledQuality | undefined)[] = [];
  // The claim each request for one named (issue #3876).
  const named: (string | undefined)[] = [];
  const room = {
    pick: null as Deferred<Captured> | null,
    pickFails: false,
    publishFails: false,
    audio: true,
    // The quality each picker was opened with.
    pickedWith: [] as ShareQuality[],
    // The size of the screen captured, for Auto to settle against (#1659).
    capture: { width: 1920, height: 1080 } as { width?: number; height?: number },
    // Issue #516: what keepScreen hands over, and whether its capture is live.
    kept: null as KeptScreen | null,
    live: true,
    // When set, the next claim waits for the test to answer it.
    claim: null as Deferred<ShareClaimResult> | null,
    // Issue #3857: when set, the next release waits for the test to answer it.
    release: null as Deferred<undefined> | null,
    // Issue #535: when set, the next publish waits for the test to settle it
    // (a share waiting for LiveKit's grant).
    publish: null as Deferred<undefined> | null,
  };
  const clock = new FakeClock();
  const stub: ShareRoom = {
    pickScreen: (quality) => {
      calls.push('pick');
      if (quality !== undefined) room.pickedWith.push(quality);
      if (room.pick !== null) return room.pick.promise;
      return room.pickFails ? Promise.reject(new Error('NotAllowedError')) : Promise.resolve({ audio: room.audio });
    },
    settled: (quality) => settleQuality(quality, room.capture),
    setShareQuality: () => Promise.resolve(),
    readShareStats: () => Promise.resolve(null),
    publishScreen: () => {
      calls.push('publish');
      const held = room.publish;
      room.publish = null;
      if (held !== null) return held.promise;
      return room.publishFails ? Promise.reject(new Error('refused')) : Promise.resolve();
    },
    stopScreen: () => {
      calls.push('stop screen');
      return Promise.resolve();
    },
    keepScreen: () => {
      calls.push('keep');
      const kept: KeptScreen = {
        audio: room.audio,
        live: () => room.live,
        onEnded: null,
        stop: () => {
          calls.push('stop kept');
        },
      };
      room.kept = kept;
      return kept;
    },
    adoptScreen: () => {
      calls.push('adopt');
    },
  };
  const share = new ScreenShare(
    {
      claim: (channel, quality, startedAt) => {
        calls.push(`claim ${channel}`);
        named.push(startedAt);
        claimedQualities.push(quality);
        const held = room.claim;
        room.claim = null;
        return held === null ? Promise.resolve(claims.shift() ?? granted) : held.promise;
      },
      release: (channel, startedAt) => {
        calls.push(`release ${channel}`);
        released.push(startedAt);
        const held = room.release;
        room.release = null;
        return held === null ? Promise.resolve() : held.promise;
      },
    },
    (state) => {
      states.push(state);
    },
    clock,
  );
  return { share, stub, room, calls, released, states, clock, claimedQualities, named };
}

async function sharing(t = setup()) {
  await t.share.start('general', t.stub);
  expect(t.share.current).toEqual({ kind: 'sharing', audio: true });
  t.calls.length = 0;
  return t;
}

describe('starting a share', () => {
  it('claims, opens the picker, claims again, then publishes', async () => {
    const t = setup();
    await t.share.start('general', t.stub);
    expect(t.calls).toEqual(['claim general', 'pick', 'claim general', 'publish']);
    expect(t.states.map((s) => s.kind)).toEqual(['claiming', 'picking', 'publishing', 'sharing']);
    expect(t.share.current).toEqual({ kind: 'sharing', audio: true });
  });

  it('sends the picker quality on the claim and again when it changes while live', async () => {
    const t = setup();
    const picked: ShareQuality = { resolution: '720p', frameRate: 15 };
    await t.share.start('general', t.stub, picked);
    expect(t.claimedQualities).toEqual([picked, picked]);
    const changed: ShareQuality = { resolution: 'source', frameRate: 60 };
    await t.share.changeQuality(changed);
    expect(t.claimedQualities).toEqual([picked, picked, changed]);
  });

  // Auto (issue #1659) is local: every claim declares a concrete value, the
  // provisional 1080p30 before the capture is known and what the capture
  // resolved after it.
  it.each([
    { what: 'a 1080p screen is shared as it is', capture: { width: 1920, height: 1080 }, want: { resolution: 'source', frameRate: 30 } },
    { what: 'a screen of 1920 px across is Source', capture: { width: 1920, height: 1200 }, want: { resolution: 'source', frameRate: 30 } },
    { what: 'a 1440p screen is 1080p', capture: { width: 2560, height: 1440 }, want: { resolution: '1080p', frameRate: 30 } },
    { what: 'a 4K screen is 1080p', capture: { width: 3840, height: 2160 }, want: { resolution: '1080p', frameRate: 30 } },
    { what: 'a portrait screen counts its longest side', capture: { width: 1440, height: 2560 }, want: { resolution: '1080p', frameRate: 30 } },
    { what: 'a small portrait screen is Source', capture: { width: 1080, height: 1920 }, want: { resolution: 'source', frameRate: 30 } },
    { what: 'a size the browser does not report is 1080p', capture: {}, want: { resolution: '1080p', frameRate: 30 } },
  ] satisfies { what: string; capture: { width?: number; height?: number }; want: SettledQuality }[])('Auto: $what', async ({ capture, want }) => {
    const t = setup();
    t.room.capture = capture;
    await t.share.start('general', t.stub, { resolution: 'auto', frameRate: 30 });
    expect(t.claimedQualities).toEqual([{ resolution: '1080p', frameRate: 30 }, want]);
    expect(JSON.stringify(t.claimedQualities)).not.toContain('auto');
  });

  it('Auto declares its resolved value again on a resume, and on a change back to Auto while live', async () => {
    const t = setup([granted, granted, granted, granted, granted]);
    t.room.capture = { width: 1920, height: 1080 };
    await t.share.start('general', t.stub, { resolution: 'auto', frameRate: 30 });
    t.share.presence('me');
    t.share.presence('none', { reason: 'rotated', started_at: '2026-10-16T00:00:00.000Z', ended_at: '2026-10-16T00:01:00.000Z' });
    await t.share.lost(true);
    t.share.connected('general', t.stub);
    await settle();
    expect(t.claimedQualities.at(-1)).toEqual({ resolution: 'source', frameRate: 30 });
    await t.share.changeQuality({ resolution: '720p', frameRate: 60 });
    t.room.capture = { width: 3840, height: 2160 };
    await t.share.changeQuality({ resolution: 'auto', frameRate: 30 });
    expect(t.claimedQualities.at(-1)).toEqual({ resolution: '1080p', frameRate: 30 });
    expect(t.claimedQualities.every((q) => q?.resolution !== ('auto' as string))).toBe(true);
  });

  it('a quality changed while the picker is open is the one the second claim sends', async () => {
    const t = setup();
    t.room.pick = deferred<Captured>();
    const picked: ShareQuality = { resolution: '1080p', frameRate: 30 };
    const start = t.share.start('general', t.stub, picked);
    await settle();
    expect(t.share.current.kind).toBe('picking');
    const meanwhile: ShareQuality = { resolution: '720p', frameRate: 60 };
    expect(await t.share.changeQuality(meanwhile)).toBe('sent');
    t.room.pick.resolve({ audio: true });
    await start;
    expect(t.claimedQualities).toEqual([picked, meanwhile]);
  });

  it('a quality change answered with a new claim adopts its started_at: the next release names it', async () => {
    const t = await sharing();
    const anew: ShareClaimResult = { ok: true, value: { principal_id: 7, started_at: '2026-10-16T00:05:00.000Z', audio: true, quality: { resolution: '720p', frame_rate: 30 } } };
    const answer = deferred<ShareClaimResult>();
    t.room.claim = answer;
    const change = t.share.changeQuality({ resolution: '720p', frameRate: 30 });
    answer.resolve(anew);
    expect(await change).toBe('sent');
    await t.share.stop('self');
    expect(t.released).toEqual(['2026-10-16T00:05:00.000Z']);
  });

  it.each([
    ['full', busy],
    ['no session', noSession],
  ])('a quality change answered %s ends the share as the server ending it, with nothing released', async (_name, answer) => {
    const t = await sharing(setup([granted, granted, answer]));
    expect(await t.share.changeQuality({ resolution: '720p', frameRate: 15 })).toBe('sent');
    expect(t.calls).toEqual(['claim general', 'stop screen']);
    expect(t.released).toEqual([]);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'server' });
  });

  it('a quality change over the rate bound keeps the choice and sends it once more after Retry-After, the newest by then', async () => {
    const limited: ShareClaimResult = { ok: false, failure: 'invalid', status: 429, code: 'rate_limited', retryAfter: 2 };
    const t = await sharing(setup([granted, granted, limited, limited]));
    expect(await t.share.changeQuality({ resolution: '720p', frameRate: 15 })).toBe('later');
    expect(t.share.current).toEqual({ kind: 'sharing', audio: true });
    t.clock.advance(1999);
    await settle();
    expect(t.calls).toEqual(['claim general']);
    t.clock.advance(1);
    await settle();
    expect(t.calls).toEqual(['claim general', 'claim general']);
    expect(t.claimedQualities.slice(2)).toEqual([{ resolution: '720p', frameRate: 15 }, { resolution: '720p', frameRate: 15 }]);
    // Refused again: once is all, and the share goes on.
    t.clock.advance(60_000);
    await settle();
    expect(t.calls).toEqual(['claim general', 'claim general']);
    expect(t.share.current).toEqual({ kind: 'sharing', audio: true });
  });

  it('a later choice replaces the one waiting to be sent again, and a stop drops it', async () => {
    const limited: ShareClaimResult = { ok: false, failure: 'invalid', status: 429, code: 'rate_limited', retryAfter: 1 };
    const t = await sharing(setup([granted, granted, limited, limited]));
    await t.share.changeQuality({ resolution: '720p', frameRate: 15 });
    expect(await t.share.changeQuality({ resolution: 'source', frameRate: 60 })).toBe('later');
    t.clock.advance(1000);
    await settle();
    // One send, of the newest choice.
    expect(t.claimedQualities.slice(2)).toEqual([{ resolution: '720p', frameRate: 15 }, { resolution: 'source', frameRate: 60 }, { resolution: 'source', frameRate: 60 }]);
    const u = await sharing(setup([granted, granted, limited]));
    await u.share.changeQuality({ resolution: '720p', frameRate: 15 });
    await u.share.stop('self');
    u.calls.length = 0;
    u.clock.advance(60_000);
    await settle();
    expect(u.calls).toEqual([]);
  });

  it('quality changes go one at a time: choices made while one is on its way are sent once, newest, after it is answered', async () => {
    const t = await sharing();
    const first = deferred<ShareClaimResult>();
    t.room.claim = first;
    const low: ShareQuality = { resolution: '720p', frameRate: 15 };
    const mid: ShareQuality = { resolution: '1080p', frameRate: 30 };
    const top: ShareQuality = { resolution: 'source', frameRate: 60 };
    const a = t.share.changeQuality(low);
    const b = t.share.changeQuality(mid);
    const c = t.share.changeQuality(top);
    await settle();
    // Only the first is on its way: a newer one cannot overtake it.
    expect(t.calls).toEqual(['claim general']);
    const second = deferred<ShareClaimResult>();
    t.room.claim = second;
    first.resolve(granted);
    await settle();
    // Then the newest alone; the one in between is never sent.
    expect(t.calls).toEqual(['claim general', 'claim general']);
    expect(t.claimedQualities.slice(2)).toEqual([low, top]);
    second.resolve(granted);
    expect(await Promise.all([a, b, c])).toEqual(['sent', 'sent', 'sent']);
    // The last quality conchd was sent is the last one chosen.
    expect(t.claimedQualities.at(-1)).toEqual(top);
    // Nothing more waits.
    await settle();
    expect(t.calls).toHaveLength(2);
  });

  it('a quality change that lands after Stop sharing has its grant released by its own started_at', async () => {
    const t = await sharing();
    const late = deferred<ShareClaimResult>();
    t.room.claim = late;
    const change = t.share.changeQuality({ resolution: '720p', frameRate: 15 });
    await t.share.stop('self');
    expect(t.released).toEqual(['2026-10-16T00:00:00.000Z']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'self' });
    // conchd took the late change as a new claim, after the stop.
    late.resolve({ ok: true, value: { principal_id: 7, started_at: '2026-10-16T00:09:00.000Z', audio: true, quality: { resolution: '720p', frame_rate: 15 } } });
    await change;
    expect(t.released).toEqual(['2026-10-16T00:00:00.000Z', '2026-10-16T00:09:00.000Z']);
    // Nothing else changed: the share stays stopped.
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'self' });
  });

  it('says when no sound was obtained', async () => {
    const t = setup();
    t.room.audio = false;
    await t.share.start('general', t.stub);
    expect(t.share.current).toEqual({ kind: 'sharing', audio: false });
  });

  it('someone else sharing is told before the picker opens, and nothing is released', async () => {
    const t = setup([busy]);
    await t.share.start('general', t.stub);
    expect(t.calls).toEqual(['claim general']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'full' });
  });

  it('a claim refused for another reason says which', async () => {
    for (const [answer, end] of [
      [noSession, 'not_connected'],
      [unavailable, 'unavailable'],
      [{ ok: false, failure: 'network' }, 'unavailable'],
      [{ ok: false, failure: 'invalid', status: 403, code: 'voice_not_allowed' }, 'failed'],
    ] as const) {
      const t = setup([answer]);
      await t.share.start('general', t.stub);
      expect(t.share.current, JSON.stringify(answer)).toEqual({ kind: 'idle', ended: end });
      expect(t.calls).toEqual(['claim general']);
    }
  });

  it('a picker closed without choosing releases the claim', async () => {
    const t = setup();
    t.room.pickFails = true;
    await t.share.start('general', t.stub);
    expect(t.calls).toEqual(['claim general', 'pick', 'release general']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'cancelled' });
  });

  it('a full answer after the picker stops the capture and releases the earlier claim', async () => {
    const t = setup([granted, busy]);
    await t.share.start('general', t.stub);
    expect(t.calls).toEqual(['claim general', 'pick', 'claim general', 'stop screen', 'release general']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'full' });
  });

  it('a second claim that fails otherwise stops the capture and releases the first', async () => {
    const t = setup([granted, unavailable]);
    await t.share.start('general', t.stub);
    expect(t.calls).toEqual(['claim general', 'pick', 'claim general', 'stop screen', 'release general']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'unavailable' });
  });

  it('a refused publish stops the capture and releases the claim', async () => {
    const t = setup();
    t.room.publishFails = true;
    await t.share.start('general', t.stub);
    expect(t.calls).toEqual(['claim general', 'pick', 'claim general', 'publish', 'stop screen', 'release general']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'failed' });
  });

  it('does not start twice', async () => {
    const t = await sharing();
    await t.share.start('general', t.stub);
    expect(t.calls).toEqual([]);
  });

  it('a stop while the picker is open releases at once, and stops what is picked when it comes', async () => {
    const t = setup();
    t.room.pick = deferred();
    const started = t.share.start('general', t.stub);
    await settle();
    expect(t.share.current.kind).toBe('picking');
    await t.share.stop('left');
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'left' });
    t.room.pick.resolve({ audio: true });
    await started;
    expect(t.calls).toEqual(['claim general', 'pick', 'stop screen', 'release general', 'stop screen']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'left' });
  });
});

// A choice made while the share is being claimed, picked, published or resumed
// (issue #1659): the picker opens with the choice as it is, and conchd ends
// with the declaration that matches the picture that is published, to Auto and
// from it. The stub captures a 1920x1080 screen, which Auto shares as Source.
describe('a quality change before the share is live', () => {
  const auto: ShareQuality = { resolution: 'auto', frameRate: 30 };
  const low: ShareQuality = { resolution: '720p', frameRate: 15 };
  const wide: ShareQuality = { resolution: '1080p', frameRate: 60 };
  const q = (resolution: SettledQuality['resolution'], frameRate: SettledQuality['frameRate']): SettledQuality => ({ resolution, frameRate });

  // The claim bodies after the first (a first claim is the choice at the start,
  // or what Auto declares before a capture), and what the picker was opened with.
  async function through(phase: 'claiming' | 'picking' | 'publishing' | 'resuming', from: ShareQuality, to: ShareQuality) {
    const t = setup();
    if (phase === 'claiming') {
      t.room.claim = deferred<ShareClaimResult>();
      const first = t.room.claim;
      const start = t.share.start('general', t.stub, from);
      await settle();
      expect(t.share.current.kind).toBe('claiming');
      await t.share.changeQuality(to);
      first.resolve(granted);
      await start;
    } else if (phase === 'picking') {
      t.room.pick = deferred<Captured>();
      const pick = t.room.pick;
      const start = t.share.start('general', t.stub, from);
      await settle();
      expect(t.share.current.kind).toBe('picking');
      await t.share.changeQuality(to);
      pick.resolve({ audio: true });
      await start;
    } else if (phase === 'publishing') {
      t.room.publish = deferred<undefined>();
      const publish = t.room.publish;
      const start = t.share.start('general', t.stub, from);
      await settle();
      expect(t.share.current.kind).toBe('publishing');
      await t.share.changeQuality(to);
      publish.resolve(undefined);
      await start;
      await settle();
    } else {
      await t.share.start('general', t.stub, from);
      t.share.presence('me');
      t.share.presence('none', { reason: 'rotated', started_at: '2026-10-16T00:00:00.000Z', ended_at: '2026-10-16T00:01:00.000Z' });
      await t.share.lost(true);
      expect(t.share.current.kind).toBe('resuming');
      await t.share.changeQuality(to);
      t.share.connected('general', t.stub);
      await settle();
    }
    expect(t.share.current.kind === 'sharing' || t.share.current.kind === 'publishing').toBe(true);
    return t;
  }

  it.each([
    { phase: 'claiming', from: low, to: auto, picked: auto, last: q('source', 30) },
    { phase: 'claiming', from: auto, to: wide, picked: wide, last: q('1080p', 60) },
    { phase: 'picking', from: low, to: auto, picked: low, last: q('source', 30) },
    { phase: 'picking', from: auto, to: low, picked: auto, last: q('720p', 15) },
    { phase: 'publishing', from: low, to: auto, picked: low, last: q('source', 30) },
    { phase: 'publishing', from: auto, to: wide, picked: auto, last: q('1080p', 60) },
    { phase: 'resuming', from: low, to: auto, picked: low, last: q('source', 30) },
    { phase: 'resuming', from: auto, to: low, picked: auto, last: q('720p', 15) },
  ] as const)('$phase, to $to.resolution from $from.resolution: conchd ends with $last.resolution/$last.frameRate', async ({ phase, from, to, picked, last }) => {
    const t = await through(phase, from, to);
    // The picker was opened with the choice as it was when it opened.
    expect(t.room.pickedWith[0]).toEqual(picked);
    // The last thing conchd was told is what the picture is published as.
    expect(t.claimedQualities.at(-1)).toEqual(last);
    expect(t.claimedQualities.every((c) => c?.resolution !== ('auto' as string))).toBe(true);
    // Live, an Auto choice says what it came to, for the sharer's readout; a
    // concrete one is its own.
    const state = t.share.current;
    expect(state.kind).toBe('sharing');
    if (state.kind === 'sharing') expect(state.settled).toEqual(to.resolution === 'auto' ? last : undefined);
  });

  it('keeps the settled quality of an Auto share in step with a change while live', async () => {
    const t = setup();
    await t.share.start('general', t.stub, auto);
    expect(t.share.current).toEqual({ kind: 'sharing', audio: true, settled: q('source', 30) });
    t.room.capture = { width: 3840, height: 2160 };
    await t.share.changeQuality(auto);
    expect(t.share.current).toEqual({ kind: 'sharing', audio: true, settled: q('1080p', 30) });
    await t.share.changeQuality(low);
    expect(t.share.current).toEqual({ kind: 'sharing', audio: true });
  });
});

describe('stopping a share', () => {
  it('by the sharer, the browser, leaving or a lost connection: stops publishing and tells conchd', async () => {
    for (const cause of ['self', 'browser', 'left', 'lost'] as const) {
      const t = await sharing();
      await t.share.stop(cause);
      expect(t.calls, cause).toEqual(['stop screen', 'release general']);
      expect(t.share.current).toEqual({ kind: 'idle', ended: cause });
    }
  });

  it("the browser's own stop control, seen by the room", async () => {
    const t = await sharing();
    t.share.ended('browser');
    await settle();
    expect(t.calls).toEqual(['stop screen', 'release general']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'browser' });
  });

  it('a share the server withdrew stops publishing and does not ask conchd', async () => {
    const t = await sharing();
    t.share.ended('server');
    await settle();
    expect(t.calls).toEqual(['stop screen']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'server' });
  });

  it('presence without the sharer, once it showed them, is the server ending it', async () => {
    const t = await sharing();
    // Before presence has shown the share, its absence is only late news.
    t.share.presence('none');
    expect(t.share.current.kind).toBe('sharing');
    t.share.presence('me');
    t.share.presence('none');
    await settle();
    expect(t.calls).toEqual(['stop screen']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'server' });
  });

  it('presence is not looked at while the picker is open: the claim is made again after it', async () => {
    const t = setup();
    t.room.pick = deferred();
    const started = t.share.start('general', t.stub);
    await settle();
    t.share.presence('me');
    // The first claim lapsed while the person chose.
    t.share.presence('none');
    t.room.pick.resolve({ audio: false });
    await started;
    expect(t.share.current).toEqual({ kind: 'sharing', audio: false });
  });

  it('a reconnect claims again; a share now someone else\'s ends as the server\'s', async () => {
    const t = await sharing(setup([granted, granted, granted, busy]));
    await t.share.reconnected();
    expect(t.calls).toEqual(['claim general']);
    expect(t.share.current.kind).toBe('sharing');
    await t.share.reconnected();
    expect(t.calls).toEqual(['claim general', 'claim general', 'stop screen']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'server' });
  });

  it('a reconnect claim that fails for another reason leaves the share to the server', async () => {
    const t = await sharing(setup([granted, granted, unavailable]));
    await t.share.reconnected();
    expect(t.share.current.kind).toBe('sharing');
  });

  // Security review of #444: conchd's stop ends whoever holds the share when
  // the caller is an operator, so a stop sent once the claim lapsed would end
  // someone else's share as a moderation stop.
  describe("never stops a share that is no longer this person's", () => {
    async function lapsedWhilePicking(then: (t: ReturnType<typeof setup>) => Promise<void>) {
      const t = setup();
      t.room.pick = deferred();
      const started = t.share.start('general', t.stub);
      await settle();
      expect(t.share.current.kind).toBe('picking');
      // The picker stays open past conchd's wait: the claim lapses, and bea
      // claims the room's share.
      t.share.presence('none');
      t.share.presence('other');
      await then(t);
      await started;
      return t;
    }

    it('an operator who closes the picker late asks nothing of conchd', async () => {
      const t = await lapsedWhilePicking(async (t) => {
        t.room.pick?.reject(new Error('NotAllowedError'));
        await settle();
      });
      expect(t.calls).toEqual(['claim general', 'pick']);
      expect(t.share.current).toEqual({ kind: 'idle', ended: 'cancelled' });
    });

    it('an operator who clicks Stop sharing late asks nothing of conchd', async () => {
      const t = await lapsedWhilePicking(async (t) => {
        await t.share.stop('self');
        t.room.pick?.resolve({ audio: true });
      });
      expect(t.calls.filter((c) => c.startsWith('release'))).toEqual([]);
      expect(t.share.current).toEqual({ kind: 'idle', ended: 'self' });
    });

    it('leaving voice late asks nothing of conchd', async () => {
      const t = await lapsedWhilePicking(async (t) => {
        await t.share.stop('left');
        t.room.pick?.resolve({ audio: true });
      });
      expect(t.calls.filter((c) => c.startsWith('release'))).toEqual([]);
    });

    it('a share shown as someone else\'s while sharing is not stopped when this page stops', async () => {
      const t = await sharing();
      t.share.presence('me');
      // Presence moves to another holder (the server ended ours, and bea
      // claimed): this page stops publishing, and asks nothing of conchd.
      t.share.presence('other');
      await settle();
      await t.share.stop('self');
      expect(t.calls.filter((c) => c.startsWith('release'))).toEqual([]);
    });

    it('a share still shown as ours is asked to stop, once', async () => {
      const t = await sharing();
      t.share.presence('me');
      await t.share.stop('self');
      await t.share.stop('self');
      expect(t.calls.filter((c) => c.startsWith('release'))).toEqual(['release general']);
    });

    it('a claim granted after a stop was asked for is let go', async () => {
      const t = setup();
      let answer: (r: ShareClaimResult) => void = () => undefined;
      const share = new ScreenShare(
        {
          claim: () => new Promise<ShareClaimResult>((resolve) => {
            answer = resolve;
          }),
          release: (channel) => {
            t.calls.push(`release ${channel}`);
            return Promise.resolve();
          },
        },
        () => undefined,
        new FakeClock(),
      );
      const started = share.start('general', t.stub);
      await share.stop('self');
      // Nothing was held when the stop was asked for.
      expect(t.calls.filter((c) => c.startsWith('release'))).toEqual([]);
      answer(granted);
      await started;
      expect(t.calls.filter((c) => c.startsWith('release'))).toEqual(['release general']);
    });
  });

  // Issue #487: every release names the claim it means, so conchd refuses one
  // that comes after that claim ended, whatever this page believed.
  describe('names the claim it releases', () => {
    const later: ShareClaimResult = { ok: true, value: { principal_id: 7, started_at: '2026-10-16T00:00:20.000Z', audio: true } };

    it('a stop names the claim held', async () => {
      const t = await sharing();
      await t.share.stop('self');
      expect(t.released).toEqual(['2026-10-16T00:00:00.000Z']);
    });

    it('a claim that lapsed in the picker and was made anew is released by its new time', async () => {
      const t = await sharing(setup([granted, later]));
      await t.share.stop('self');
      expect(t.released).toEqual(['2026-10-16T00:00:20.000Z']);
    });

    it('a picker closed without choosing names the first claim', async () => {
      const t = setup();
      t.room.pickFails = true;
      await t.share.start('general', t.stub);
      expect(t.released).toEqual(['2026-10-16T00:00:00.000Z']);
    });
  });

  it('a stop when nothing is shared does nothing', async () => {
    const t = setup();
    await t.share.stop('self');
    t.share.ended('server');
    t.share.presence('none');
    expect(t.calls).toEqual([]);
    expect(t.share.current).toEqual({ kind: 'idle', ended: null });
  });
});

// Issue #487: the sharer's own presence says why the server ended the share,
// for the share of the last claim (by its started_at).
describe('why the server ended it', () => {
  const ended = (reason: VoiceShareEndReason, startedAt = '2026-10-16T00:00:00.000Z'): VoiceShareEnded => ({
    reason,
    started_at: startedAt,
    ended_at: '2026-10-16T00:01:00.000Z',
  });

  // 'rotated' is not an end while the capture lasts: the share is resumed
  // (issue #516, below).
  it('presence that ends the share says why, for each reason', async () => {
    for (const [reason, end] of [
      ['operator', 'operator'],
      ['access_lost', 'access_lost'],
      ['idle', 'idle'],
      // Not in the room, by the server; the page did not leave (issue #3825).
      ['left', 'lost'],
      ['self', 'self'],
    ] as const) {
      const t = await sharing();
      t.share.presence('me');
      t.share.presence('none', ended(reason));
      await settle();
      expect(t.share.current, reason).toEqual({ kind: 'idle', ended: end });
      expect(t.calls, reason).toEqual(['stop screen']);
    }
  });

  it('a reason that comes after the room withdrew the share is said then', async () => {
    const t = await sharing();
    t.share.ended('server');
    await settle();
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'server' });
    t.share.presence('none', ended('operator'));
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'operator' });
  });

  it('a reason that came first is used when the room withdraws the share', async () => {
    const t = await sharing();
    // The frame and the withdrawal race; here the frame wins but still shows
    // the share (an older picture), so only the withdrawal ends it.
    t.share.presence('me', ended('idle'));
    expect(t.share.current.kind).toBe('sharing');
    t.share.ended('server');
    await settle();
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'idle' });
  });

  it('a reason about another share is not this one\'s', async () => {
    const t = await sharing();
    t.share.presence('me');
    t.share.presence('none', ended('operator', '2026-10-15T23:00:00.000Z'));
    await settle();
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'server' });
  });

  it('the same moment written another way is the same share', async () => {
    const t = await sharing();
    t.share.presence('me');
    t.share.presence('none', ended('operator', '2026-10-16T02:00:00.000+02:00'));
    await settle();
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'operator' });
  });

  it('the reason a last share ended does not colour the next one', async () => {
    const later: ShareClaimResult = { ok: true, value: { principal_id: 7, started_at: '2026-10-16T00:02:00.000Z', audio: true } };
    const t = await sharing(setup([granted, granted, later, later]));
    t.share.presence('me');
    t.share.presence('none', ended('operator'));
    await settle();
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'operator' });
    await t.share.start('general', t.stub);
    // The document still carries the old reason while the new share runs.
    t.share.presence('me', ended('operator'));
    t.share.presence('none', ended('operator'));
    await settle();
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'server' });
  });

  it('a share this page stopped itself keeps its own words', async () => {
    const t = await sharing();
    await t.share.stop('left');
    t.share.presence('none', ended('self'));
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'left' });
  });

  it('says each reason in its own words, and never names who stopped it', () => {
    expect(endedNote('operator')).toBe('An operator stopped your share.');
    expect(endedNote('left')).toBe('You left voice, so your share ended.');
    expect(endedNote('access_lost')).toBe('Your share ended: you no longer have voice in this channel.');
    expect(endedNote('access_lost', false)).toBe('Your share ended: you no longer have voice in this channel.');
    expect(endedNote('access_lost', true)).toBe("Your share ended: you're no longer allowed to share in this channel.");
    expect(endedNote('rotated')).toBe('Your share ended because the voice room was renewed. Share again once you are back in voice.');
    expect(endedNote('idle')).toBe('Your share ended because no picture of it reached the server for a while.');
    expect(endedNote('self')).toBe('You stopped sharing.');
    expect(endedNote('lost')).toBe('Your share ended when the voice connection dropped. Share again if you want to.');
    expect(endedNote('server')).toBe('The server ended your share.');
    expect(endedNote('server_interrupted')).toBe('Your share ended because the connection to the server was interrupted. Share again if you want to.');
  });
});

// Issue #3825: a restart is not said to be an operator's stop, nor a leave.
// Each step is what conchd and LiveKit did in a real run of that cause.
describe('a share ended by an interruption', () => {
  const ended = (reason: VoiceShareEndReason): VoiceShareEnded => ({ reason, started_at: '2026-10-16T00:00:00.000Z', ended_at: '2026-10-16T00:01:00.000Z' });
  type T = Awaited<ReturnType<typeof sharing>>;
  const shown = (t: T) => { t.share.presence('me'); };
  const socketLost = (t: T) => { t.share.presenceLost(); };
  const withdrawn = (t: T) => { t.share.ended('server'); };
  const none = (t: T) => { t.share.presence('none'); };
  const someoneElse = (t: T) => { t.share.presence('other'); };
  const noVoice = (t: T) => { t.share.presence('none', undefined, undefined, false); };
  const says = (reason: VoiceShareEndReason) => (t: T) => { t.share.presence('none', ended(reason)); };
  const saysWithoutVoice = (reason: VoiceShareEndReason) => (t: T) => { t.share.presence('none', ended(reason), undefined, false); };
  const saysAnother = (reason: VoiceShareEndReason) => (t: T) => { t.share.presence('none', { ...ended(reason), started_at: '2026-10-15T00:00:00.000Z' }, undefined, false); };
  it.each([
    ['conchd restarted, the socket closing first', [shown, socketLost, withdrawn, none], 'server_interrupted'],
    ['conchd restarted, the track withdrawn first', [shown, withdrawn, socketLost, none], 'server_interrupted'],
    ['conchd restarted, and did not reach LiveKit at first', [shown, socketLost, withdrawn, noVoice, none], 'server_interrupted'],
    ['conchd restarted, the track left up', [shown, socketLost, none], 'server_interrupted'],
    ['the socket lost, and nothing heard since', [shown, socketLost, withdrawn], 'server'],
    ['an operator stopped it while the socket was away', [shown, socketLost, withdrawn, says('operator')], 'operator'],
    ['the socket lost, no LiveKit at first, and an operator had stopped it', [shown, socketLost, noVoice, says('operator')], 'operator'],
    ['an operator stopped it', [shown, withdrawn, says('operator')], 'operator'],
    ['the server gave no reason, and nothing was interrupted', [shown, withdrawn, none], 'server'],
    ['the socket lost and back before it ended', [shown, socketLost, shown, withdrawn, none], 'server'],
    ['the socket lost after the server had answered', [shown, withdrawn, none, socketLost, none], 'server'],
    ['conchd lost LiveKit, and reached it again without the share', [shown, noVoice, none], 'server'],
    ['conchd lost LiveKit, and the room took the share down', [shown, noVoice, withdrawn], 'server'],
    ['conchd lost LiveKit, the room took the share down, and then a reason came', [shown, noVoice, withdrawn, says('idle')], 'idle'],
    ['conchd lost LiveKit, then the socket, and came back without the share', [shown, noVoice, socketLost, none], 'server_interrupted'],
    ['conchd lost LiveKit, and an operator stopped it then', [shown, noVoice, saysWithoutVoice('operator')], 'operator'],
    ['conchd lost LiveKit, and somebody else shares after it', [shown, noVoice, someoneElse], 'server'],
    ['an operator stopped it, said by a conchd without LiveKit', [shown, saysWithoutVoice('operator')], 'operator'],
    ['the permission was lost, said by a conchd without LiveKit', [shown, saysWithoutVoice('access_lost')], 'access_lost'],
    ['conchd lost LiveKit, then called the share idle', [shown, noVoice, says('idle')], 'idle'],
    ['conchd lost LiveKit, then did not find the sharer in the room', [shown, noVoice, says('left')], 'lost'],
  ] as const)('%s', async (_what, steps, end) => {
    const t = await sharing();
    for (const step of steps) {
      step(t);
      await settle();
    }
    expect(t.share.current).toEqual({ kind: 'idle', ended: end });
  });

  // Issue #3857: a conchd that cannot reach LiveKit shows nobody, which says
  // nothing of a share that goes on between the page and LiveKit.
  it.each([
    ['once', [shown, noVoice]],
    ['and then reached it', [shown, noVoice, shown]],
    ['again and again', [shown, noVoice, noVoice, shown, noVoice, shown]],
    ['before it ever showed the share', [noVoice, shown]],
    ['with the reason of an earlier share', [shown, saysAnother('operator')]],
    ['after the socket was lost', [shown, socketLost, noVoice]],
    ['after the socket was lost, and then reached it', [shown, socketLost, noVoice, shown]],
  ] as const)('conchd that lost LiveKit leaves the share as it is: %s', async (_what, steps) => {
    const t = await sharing();
    for (const step of steps) {
      step(t);
      await settle();
    }
    expect(t.share.current).toEqual({ kind: 'sharing', audio: true });
    expect(t.calls).toEqual([]);
    // Still this page's own to stop, and conchd is told.
    await t.share.stop('self');
    expect(t.calls).toEqual(['stop screen', 'release general']);
  });

  // Issue #3857: a conchd that cannot reach LiveKit answers a release late.
  it('a stop is over soon after the capture is, whenever conchd answers, and a new share waits for that answer', async () => {
    const t = await sharing();
    shown(t);
    noVoice(t);
    const release = deferred<undefined>();
    t.room.release = release;
    void t.share.stop('self');
    await settle();
    expect(t.calls).toEqual(['stop screen', 'release general']);
    expect(t.share.current.kind).toBe('stopping');
    t.clock.advance(releaseWait);
    await settle();
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'self' });
    void t.share.start('general', t.stub);
    await settle();
    expect(t.calls).toEqual(['stop screen', 'release general']);
    release.resolve(undefined);
    await settle();
    expect(t.calls).toEqual(['stop screen', 'release general', 'claim general', 'pick', 'claim general', 'publish']);
    expect(t.share.current.kind).toBe('sharing');
  });

  it('a new share stopped while it waits for the last release claims nothing', async () => {
    const t = await sharing();
    const release = deferred<undefined>();
    t.room.release = release;
    void t.share.stop('self');
    await settle();
    t.clock.advance(releaseWait);
    await settle();
    void t.share.start('general', t.stub);
    void t.share.stop('self');
    release.resolve(undefined);
    await settle();
    expect(t.calls).toEqual(['stop screen', 'release general', 'stop screen']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'self' });
  });

  it('the socket lost leaves a share that goes on alone', async () => {
    const t = await sharing();
    shown(t);
    socketLost(t);
    shown(t);
    await settle();
    expect(t.share.current.kind).toBe('sharing');
    expect(t.calls).not.toContain('stop screen');
  });

  it('an interruption of one share does not colour the next', async () => {
    const later: ShareClaimResult = { ok: true, value: { principal_id: 7, started_at: '2026-10-16T00:02:00.000Z', audio: true } };
    const t = await sharing(setup([granted, granted, later, later]));
    shown(t);
    withdrawn(t);
    await settle();
    socketLost(t);
    await t.share.start('general', t.stub);
    withdrawn(t);
    none(t);
    await settle();
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'server' });
  });

  // The companion's voice is the helper's, which can leave without the page.
  it('a companion whose person left voice is told so', async () => {
    const t = await sharing();
    t.share.setCompanion(true);
    shown(t);
    says('left')(t);
    await settle();
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'left' });
  });
});

// Issue #1581 (security review S1, Q-D4-2 on #1578): a desktop companion's
// share is never resumed after a renewal without a new consent, whichever of
// presence and the room says it first.
describe('a companion share is not resumable', () => {
  const rotated: VoiceShareEnded = { reason: 'rotated', started_at: '2026-10-16T00:00:00.000Z', ended_at: '2026-10-16T00:01:00.000Z' };

  it('presence first: the capture is stopped, nothing is claimed again, and the words are the renewal ones', async () => {
    const t = await sharing(setup());
    t.share.setCompanion(true);
    t.share.presence('me');
    t.share.presence('none', rotated);
    await settle();
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'rotated' });
    expect(t.calls).toEqual(['stop screen']);
    expect(t.calls).not.toContain('keep');
    // A new connection and more presence resume nothing.
    t.share.connected('general', t.stub);
    t.share.presence('none');
    await settle();
    t.clock.advance(120_000);
    await settle();
    expect(t.calls.filter((c) => c.startsWith('claim'))).toEqual([]);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'rotated' });
  });

  it('the room first, then presence: ends with the renewal words and is not resumed', async () => {
    const t = await sharing(setup());
    t.share.setCompanion(true);
    t.share.presence('me');
    t.share.ended('server');
    await settle();
    t.share.presence('none', rotated);
    await settle();
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'rotated' });
    expect(t.calls.filter((c) => c.startsWith('claim'))).toEqual([]);
    expect(t.calls).not.toContain('keep');
  });

  it('a claim granted again with a new started_at after a reconnect is released, not adopted', async () => {
    const claims: ShareClaimResult[] = [];
    const t = await sharing(setup(claims));
    claims.push({ ok: true, value: { principal_id: 7, started_at: '2026-10-16T00:05:00.000Z', audio: true } });
    t.share.setCompanion(true);
    t.share.presence('me');
    await t.share.reconnected();
    await settle();
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'rotated' });
    expect(t.released).toEqual(['2026-10-16T00:05:00.000Z']);
  });

  it('the same started_at on a reconnect is still the same share', async () => {
    const t = await sharing(setup());
    t.share.setCompanion(true);
    t.share.presence('me');
    await t.share.reconnected();
    await settle();
    expect(t.share.current).toEqual({ kind: 'sharing', audio: true });
    expect(t.released).toEqual([]);
  });

  it('a quality change answered with a new started_at is released, not adopted', async () => {
    const claims: ShareClaimResult[] = [];
    const t = await sharing(setup(claims));
    claims.push({ ok: true, value: { principal_id: 7, started_at: '2026-10-16T00:05:00.000Z', audio: true } });
    t.share.setCompanion(true);
    t.share.presence('me');
    await t.share.changeQuality({ resolution: '720p', frameRate: 30 });
    await settle();
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'rotated' });
    expect(t.released).toEqual(['2026-10-16T00:05:00.000Z']);
  });

  it('a connection lost after the renewal was told stops the share with the renewal words', async () => {
    const t = await sharing(setup());
    t.share.setCompanion(true);
    t.share.presence('me');
    t.share.presence('none', rotated);
    await t.share.lost(true);
    await settle();
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'rotated' });
    expect(t.calls).not.toContain('keep');
  });
});

// Issue #516: a share whose room was renewed (rotated) is resumed on the next
// connection, with the same capture and no picker, when conchd grants the
// claim again; and is not otherwise.
describe('resuming a share after the room was renewed', () => {
  const rotated: VoiceShareEnded = { reason: 'rotated', started_at: '2026-10-16T00:00:00.000Z', ended_at: '2026-10-16T00:01:00.000Z' };
  // The share claimed again in the new room is a new share.
  const again: ShareClaimResult = { ok: true, value: { principal_id: 7, started_at: '2026-10-16T00:01:00.000Z', audio: true } };
  const notAllowed: ShareClaimResult = { ok: false, failure: 'invalid', status: 403, code: 'voice_not_allowed' };

  // renewed: a share under way, then presence saying its room was renewed,
  // then the old connection going.
  async function renewed(claims: ShareClaimResult[] = [granted, granted, again]) {
    const t = await sharing(setup(claims));
    t.share.presence('me');
    t.share.presence('none', rotated);
    await t.share.lost(true);
    return t;
  }

  it('keeps the capture off the old connection, and on the new one claims again and publishes it, with no picker', async () => {
    const t = await renewed();
    expect(t.share.current).toEqual({ kind: 'resuming' });
    // Kept once, when presence said: nothing stopped, nothing released (the
    // old claim ended with the room).
    expect(t.calls).toEqual(['keep']);
    t.share.connected('general', t.stub);
    await settle();
    expect(t.calls).toEqual(['keep', 'claim general', 'adopt', 'publish']);
    expect(t.share.current).toEqual({ kind: 'sharing', audio: true, resumed: true });
    expect(t.states.map((s) => s.kind).slice(-3)).toEqual(['resuming', 'publishing', 'sharing']);
    // The resumed share is the new claim's: a stop names it.
    await t.share.stop('self');
    expect(t.released).toEqual(['2026-10-16T00:01:00.000Z']);
  });

  // Security review of #516: conchd says the room was renewed before it
  // deletes it, and a deletion that fails leaves it up to 30 s, with anyone
  // removed from the channel possibly still in it.
  it('stops publishing in the old room as soon as presence says it was renewed, before any disconnect', async () => {
    const t = await sharing(setup([granted, granted, again]));
    t.share.presence('me');
    t.share.presence('none', rotated);
    expect(t.share.current).toEqual({ kind: 'resuming' });
    expect(t.calls).toEqual(['keep']);
    // The old connection still up: nothing is claimed or published on it.
    t.share.presence('none', rotated);
    await settle();
    expect(t.calls).toEqual(['keep']);
    // Its going changes nothing more.
    await t.share.lost(true);
    expect(t.calls).toEqual(['keep']);
    t.share.connected('general', t.stub);
    await settle();
    expect(t.calls).toEqual(['keep', 'claim general', 'adopt', 'publish']);
  });

  it('resumes across rooms renewed one after another', async () => {
    const t = await renewed([granted, granted, noSession, again]);
    // The room is renewed again between this connection and its claim.
    t.share.connected('general', t.stub);
    await settle();
    expect(t.calls).toEqual(['keep', 'claim general']);
    expect(t.share.current).toEqual({ kind: 'resuming' });
    await t.share.lost(true);
    t.share.connected('general', t.stub);
    await settle();
    expect(t.calls).toEqual(['keep', 'claim general', 'claim general', 'adopt', 'publish']);
    expect(t.share.current).toEqual({ kind: 'sharing', audio: true, resumed: true });
  });

  it('rooms renewed one after another still give up at the limit', async () => {
    const t = await renewed([granted, granted, noSession]);
    t.share.connected('general', t.stub);
    await settle();
    t.clock.advance(resumeLimit);
    await settle();
    expect(t.calls).toEqual(['keep', 'claim general', 'stop kept']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'rotated' });
  });

  it('a room deleted before presence said why waits for presence to say it was renewed', async () => {
    const t = await sharing(setup([granted, granted, again]));
    await t.share.lost(true);
    expect(t.share.current).toEqual({ kind: 'resuming' });
    t.share.connected('general', t.stub);
    await settle();
    expect(t.calls).toEqual(['keep']);
    t.share.presence('none', rotated);
    await settle();
    expect(t.calls).toEqual(['keep', 'claim general', 'adopt', 'publish']);
    expect(t.share.current).toEqual({ kind: 'sharing', audio: true, resumed: true });
  });

  it('a share ended for any other reason is not resumed', async () => {
    for (const reason of ['operator', 'access_lost', 'idle', 'left', 'self'] as const) {
      const t = await sharing(setup([granted, granted, again]));
      await t.share.lost(true);
      t.share.connected('general', t.stub);
      t.share.presence('none', { ...rotated, reason });
      await settle();
      expect(t.calls, reason).toEqual(['keep', 'stop kept']);
      expect(t.share.current, reason).toEqual({ kind: 'idle', ended: reason === 'left' ? 'lost' : reason });
    }
  });

  it('a connection lost without the room being deleted ends the share, as before', async () => {
    const t = await sharing();
    await t.share.lost(false);
    expect(t.calls).toEqual(['stop screen', 'release general']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'lost' });
  });

  it('a capture the browser ended is not resumed', async () => {
    // Ended before the old connection went: the capture was taken off it
    // when presence said, and says so itself.
    const before = await sharing();
    before.share.presence('me');
    before.share.presence('none', rotated);
    before.room.live = false;
    before.room.kept?.onEnded?.();
    await settle();
    expect(before.calls).toEqual(['keep', 'stop kept']);
    expect(before.share.current).toEqual({ kind: 'idle', ended: 'browser' });

    // Ended while kept: the capture says so.
    const kept = await renewed();
    kept.room.live = false;
    kept.room.kept?.onEnded?.();
    await settle();
    expect(kept.calls).toEqual(['keep', 'stop kept']);
    expect(kept.share.current).toEqual({ kind: 'idle', ended: 'browser' });
    kept.share.connected('general', kept.stub);
    await settle();
    expect(kept.calls).toEqual(['keep', 'stop kept']);

    // Found ended when the new connection is up.
    const late = await renewed();
    late.room.live = false;
    late.share.connected('general', late.stub);
    await settle();
    expect(late.calls).toEqual(['keep', 'stop kept']);
    expect(late.share.current).toEqual({ kind: 'idle', ended: 'browser' });
  });

  it('a share stopped while it waited is not resumed', async () => {
    const t = await renewed();
    await t.share.stop('self');
    t.share.connected('general', t.stub);
    await settle();
    expect(t.calls).toEqual(['keep', 'stop kept']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'self' });
  });

  it('a claim conchd refuses stops the capture and says why', async () => {
    for (const [answer, end] of [
      [busy, 'full'],
      [notAllowed, 'failed'],
      [unavailable, 'unavailable'],
    ] as const) {
      const t = await renewed([granted, granted, answer]);
      t.share.connected('general', t.stub);
      await settle();
      expect(t.calls, end).toEqual(['keep', 'claim general', 'stop kept']);
      expect(t.share.current, end).toEqual({ kind: 'idle', ended: end });
    }
  });

  // The sharer was the one removed: conchd gives them no session, so the
  // client stops before any new connection, and nothing is claimed again.
  it('a sharer whose client stops is not resumed, and is told the room was renewed', async () => {
    const t = await renewed();
    t.share.abandon();
    await settle();
    expect(t.calls).toEqual(['keep', 'stop kept']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'rotated' });
    t.share.connected('general', t.stub);
    await settle();
    expect(t.calls).toEqual(['keep', 'stop kept']);
  });

  it('stops the capture if the share is not resumed in time', async () => {
    const t = await sharing();
    await t.share.lost(true);
    t.clock.advance(resumeLimit - 1);
    await settle();
    expect(t.share.current).toEqual({ kind: 'resuming' });
    t.clock.advance(1);
    await settle();
    // Presence never said why: the old claim is let go, in case it lasts.
    expect(t.calls).toEqual(['keep', 'stop kept', 'release general']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'lost' });
  });

  it('a resume cut short by another lost connection is made on the next', async () => {
    const t = await renewed([granted, granted, again]);
    // The first new connection goes while its claim is on its way.
    const claim = deferred<ShareClaimResult>();
    t.room.claim = claim;
    t.share.connected('general', t.stub);
    await settle();
    await t.share.lost(false);
    claim.resolve(again);
    await settle();
    expect(t.share.current).toEqual({ kind: 'resuming' });
    expect(t.calls).toEqual(['keep', 'claim general']);
    // conchd answers a holder who claims again with the share they hold.
    t.share.connected('general', t.stub);
    await settle();
    expect(t.calls).toEqual(['keep', 'claim general', 'claim general', 'adopt', 'publish']);
    expect(t.share.current).toEqual({ kind: 'sharing', audio: true, resumed: true });
  });
});

// Issue #2921: conchd retires a room, and the claims in it, before it deletes
// it, so the claim of a deleted room is not released: conchd would only refuse
// (409 voice_share_stale). The opposite mistake is the worse one, a claim still
// live that nobody releases: it shows the person as sharing and takes a place.
// Issue #3876: only the person's act claims without a name. Any other request
// goes on with the share there is, or with none.
describe('a claim names the share it goes on with', () => {
  const at = '2026-10-16T00:00:00.000Z';
  const rotated: VoiceShareEnded = { reason: 'rotated', started_at: at, ended_at: '2026-10-16T00:01:00.000Z' };
  const operator: VoiceShareEnded = { ...rotated, reason: 'operator' };
  const again: ShareClaimResult = { ok: true, value: { principal_id: 7, started_at: '2026-10-16T00:01:00.000Z', audio: true } };
  const less: ShareQuality = { resolution: '720p', frameRate: 15 };

  async function live(claims: ShareClaimResult[] = []) {
    const t = await sharing(setup([granted, granted, ...claims]));
    expect(t.named).toEqual([undefined, undefined]);
    t.share.presence('me');
    t.named.length = 0;
    return t;
  }

  it('a change of quality: one that has ended meanwhile ends the share', async () => {
    const t = await live([granted, staleClaim]);
    await t.share.changeQuality(less);
    expect(t.share.current.kind).toBe('sharing');
    await t.share.changeQuality({ ...less, frameRate: 30 });
    expect(t.named).toEqual([at, at]);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'server' });
    expect(t.calls).toEqual(['claim general', 'claim general', 'stop screen']);
  });

  it('a change of quality on an older conchd is asked as it was before', async () => {
    const t = await live([olderConchd, granted]);
    await t.share.changeQuality(less);
    expect(t.named).toEqual([at, undefined]);
    expect(t.claimedQualities.slice(-2)).toEqual([less, less]);
    expect(t.share.current.kind).toBe('sharing');
  });

  it('a change of quality on an older conchd is not asked again once the share is stopped', async () => {
    const t = await live();
    const answer = (t.room.claim = deferred<ShareClaimResult>());
    const change = t.share.changeQuality(less);
    await t.share.stop('self');
    answer.resolve(olderConchd);
    await change;
    expect(t.named).toEqual([at]);
  });

  it.each([
    ['still holds it', granted, 'sharing'],
    ['says it has ended', staleClaim, 'idle'],
    ['is an older one', olderConchd, 'sharing'],
    ['cannot be asked', unavailable, 'sharing'],
  ] as const)('a reconnect that took nothing down, where conchd %s', async (_what, answer, kind) => {
    const t = await live([answer]);
    await t.share.reconnected();
    expect(t.named).toEqual([at]);
    expect(t.share.current.kind).toBe(kind);
  });

  it.each([
    ['takes it on', again, { kind: 'sharing', audio: true, resumed: true }],
    ['says it has ended', staleClaim, { kind: 'idle', ended: 'rotated' }],
    ['is an older one', olderConchd, { kind: 'idle', ended: 'rotated' }],
  ] as const)('a room renewed, where conchd %s', async (_what, answer, state) => {
    const t = await live([answer]);
    t.share.presence('none', rotated);
    await t.share.lost(true);
    t.share.connected('general', t.stub);
    await settle();
    expect(t.named).toEqual([at]);
    expect(t.share.current).toEqual(state);
  });

  // An operator stopped it while it waited for the next room: conchd turns the
  // renewal's record into the operator's, and refuses the claim (issue #3876).
  it.each(['before the next connection', 'before conchd answers', 'after conchd refused'] as const)('a room renewed, and an operator stops the share %s: it says so', async (when) => {
    const t = await live([staleClaim]);
    t.share.presence('none', rotated);
    await t.share.lost(true);
    const byOperator = async () => {
      t.share.presence('none', { ...operator, ended_at: '2026-10-16T00:01:05.000Z' });
      await settle();
    };
    if (when === 'before the next connection') await byOperator();
    const answer = deferred<ShareClaimResult>();
    if (when === 'before conchd answers') t.room.claim = answer;
    t.share.connected('general', t.stub);
    await settle();
    if (when === 'after conchd refused') expect(t.share.current).toEqual({ kind: 'idle', ended: 'rotated' });
    if (when !== 'before the next connection') await byOperator();
    answer.resolve(staleClaim);
    await settle();
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'operator' });
    expect(t.calls).toContain('stop kept');
    expect(t.calls).not.toContain('adopt');
  });

  // The browser ends a kept capture (its own "Stop sharing", the window shared
  // closed) while conchd is asked: a dead picture is not published.
  it.each(['a room renewed', 'a full reconnect'] as const)('%s, where the capture ends while conchd answers: nothing is published, and the claim is let go', async (what) => {
    const t = await live();
    const answer = (t.room.claim = deferred<ShareClaimResult>());
    if (what === 'a room renewed') {
      t.share.presence('none', rotated);
      await t.share.lost(true);
      t.share.connected('general', t.stub);
    } else {
      t.share.reconnecting();
      void t.share.reconnected();
    }
    await settle();
    expect(t.named).toEqual([at]);
    t.room.live = false;
    answer.resolve(what === 'a room renewed' ? again : granted);
    await settle();
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'browser' });
    expect(t.calls).not.toContain('adopt');
    expect(t.calls).not.toContain('publish');
    expect(t.released).toEqual([what === 'a room renewed' ? '2026-10-16T00:01:00.000Z' : at]);
  });

  describe('in a full reconnect', () => {
    const waiting = { kind: 'resuming', reconnecting: true };

    it('keeps the capture at once, and publishes it once conchd has answered', async () => {
      const t = await live([granted]);
      t.states.length = 0;
      t.share.reconnecting();
      expect(t.share.current).toEqual(waiting);
      // Presence goes on showing the share, and says nothing of it meanwhile.
      t.share.presence('me', undefined, at);
      await settle();
      expect(t.calls).toEqual(['keep']);
      await t.share.reconnected();
      expect(t.calls).toEqual(['keep', 'claim general', 'adopt', 'publish']);
      expect(t.named).toEqual([at]);
      expect(t.states).toEqual([waiting, { kind: 'publishing' }, { kind: 'sharing', audio: true }]);
      // The wait is over, and the share is an ordinary one again.
      t.clock.advance(resumeLimit);
      await settle();
      expect(t.share.current).toEqual({ kind: 'sharing', audio: true });
      await t.share.lost(false);
      expect(t.share.current).toEqual({ kind: 'idle', ended: 'lost' });
      expect(t.released).toEqual([at]);
    });

    it.each(['while it waits', 'while conchd is asked', 'while it is published'] as const)('stopped by an operator %s, it ends and says so', async (when) => {
      const t = await live([granted]);
      t.share.reconnecting();
      const answer = deferred<ShareClaimResult>();
      const publish = deferred<undefined>();
      if (when !== 'while it waits') {
        if (when === 'while conchd is asked') t.room.claim = answer;
        else t.room.publish = publish;
        void t.share.reconnected();
        await settle();
      }
      t.share.presence('none', operator);
      await settle();
      answer.resolve(granted);
      publish.resolve(undefined);
      await settle();
      await t.share.reconnected();
      expect(t.share.current).toEqual({ kind: 'idle', ended: 'operator' });
      expect(t.calls).toContain(when === 'while it is published' ? 'stop screen' : 'stop kept');
      expect(t.calls.filter((c) => c === 'publish')).toHaveLength(when === 'while it is published' ? 1 : 0);
      expect(t.released).toEqual([]);
    });

    it.each(['the reconnect', 'conchd answers', 'conchd refuses'] as const)('a room renewed before %s: the next connection carries the share', async (when) => {
      const t = await live([again]);
      t.share.reconnecting();
      const answer = deferred<ShareClaimResult>();
      if (when !== 'the reconnect') {
        t.room.claim = answer;
        void t.share.reconnected();
      }
      t.share.presence('none', rotated);
      expect(t.share.current).toEqual({ kind: 'resuming' });
      answer.resolve(when === 'conchd refuses' ? noSession : granted);
      await t.share.reconnected();
      await settle();
      // Nothing is published in the room that was renewed.
      expect(t.calls).not.toContain('publish');
      await t.share.lost(true);
      t.share.connected('general', t.stub);
      await settle();
      expect(t.calls.slice(-3)).toEqual(['claim general', 'adopt', 'publish']);
      expect(t.named.at(-1)).toBe(at);
      expect(t.share.current).toEqual({ kind: 'sharing', audio: true, resumed: true });
    });

    it.each(['while it waits', 'while it is published'] as const)('a room deleted %s: the next connection waits for the word that it was renewed', async (when) => {
      const t = await live(when === 'while it waits' ? [again] : [granted, again]);
      t.share.reconnecting();
      if (when === 'while it is published') {
        t.room.publish = deferred<undefined>();
        void t.share.reconnected();
        await settle();
      }
      await t.share.lost(true);
      expect(t.share.current).toEqual({ kind: 'resuming' });
      const asked = t.named.length;
      t.share.connected('general', t.stub);
      await settle();
      expect(t.named).toHaveLength(asked);
      t.share.presence('none', rotated);
      await settle();
      expect(t.named).toHaveLength(asked + 1);
      expect(t.share.current).toMatchObject({ kind: 'sharing', resumed: true });
    });

    it('one stopped and shared anew before the connection is back is claimed again, by its own name', async () => {
      const t = await live([again, again]);
      t.share.reconnecting();
      await t.share.stop('self');
      await t.share.start('general', t.stub);
      await t.share.reconnected();
      expect(t.named).toEqual([undefined, undefined, '2026-10-16T00:01:00.000Z']);
      expect(t.share.current).toEqual({ kind: 'sharing', audio: true });
    });

    it('a companion share is not kept: it ends, as before', async () => {
      const t = setup();
      t.share.setCompanion(true);
      await sharing(t);
      t.share.reconnecting();
      await settle();
      expect(t.calls).toEqual(['stop screen']);
      expect(t.share.current).toEqual({ kind: 'idle', ended: 'server' });
      await t.share.reconnected();
      expect(t.calls).toEqual(['stop screen']);
    });

    it('a share not live yet ends', async () => {
      const t = setup();
      t.room.publish = deferred<undefined>();
      void t.share.start('general', t.stub);
      await settle();
      expect(t.share.current.kind).toBe('publishing');
      t.share.reconnecting();
      await settle();
      expect(t.share.current).toEqual({ kind: 'idle', ended: 'server' });
      expect(t.calls).not.toContain('keep');
    });
  });
});

describe('a claim whose room was deleted', () => {
  const first = '2026-10-16T00:00:00.000Z';
  const second = '2026-10-16T00:01:00.000Z';
  const grant = (startedAt: string): ShareClaimResult => ({ ok: true, value: { principal_id: 7, started_at: startedAt, audio: true } });
  const over = (reason: VoiceShareEndReason): VoiceShareEnded => ({ reason, started_at: first, ended_at: second });
  type Test = ReturnType<typeof setup>;

  // resuming: a share whose room was deleted, with presence silent about it.
  async function deleted(claims: ShareClaimResult[] = [granted, granted]): Promise<Test> {
    const t = await sharing(setup(claims));
    t.share.presence('me', undefined, first);
    await t.share.lost(true);
    expect(t.share.current).toEqual({ kind: 'resuming' });
    return t;
  }

  it.each([
    ['Stop sharing', (t: Test) => t.share.stop('self'), 'self'],
    ['leaving voice', (t: Test) => t.share.stop('left'), 'left'],
    ["the browser's own stop control", (t: Test) => { t.room.kept?.onEnded?.(); }, 'browser'],
    ['the client stopping', (t: Test) => { t.share.abandon(); }, 'lost'],
  ] as const)('is not released by %s', async (_name, end, ended) => {
    const t = await deleted();
    await end(t);
    await settle();
    expect(t.share.current).toEqual({ kind: 'idle', ended });
    expect(t.released).toEqual([]);
    // Presence says the claim ended, and there is still nothing to release.
    t.share.presence('none', over('rotated'));
    await settle();
    expect(t.released).toEqual([]);
  });

  it('is not released when the room goes while a stop is under way', async () => {
    const t = setup();
    const taken = deferred<undefined>();
    await t.share.start('general', { ...t.stub, stopScreen: () => taken.promise });
    const stopped = t.share.stop('self');
    await t.share.lost(true);
    taken.resolve(undefined);
    await stopped;
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'self' });
    expect(t.released).toEqual([]);
  });

  it('is not released when the room goes while the picker is open', async () => {
    const t = setup();
    t.room.pick = deferred();
    const started = t.share.start('general', t.stub);
    await settle();
    await t.share.lost(true);
    t.room.pick.reject(new Error('NotAllowedError'));
    await started;
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'lost' });
    expect(t.released).toEqual([]);
  });

  it('is released when the connection is lost and the room was not deleted', async () => {
    const t = await sharing();
    t.share.presence('me', undefined, first);
    await t.share.lost(false);
    expect(t.released).toEqual([first]);
  });

  it('is released after all by a stop, once presence shows it still held', async () => {
    const t = await deleted();
    t.share.presence('me', undefined, first);
    await t.share.stop('self');
    expect(t.released).toEqual([first]);
  });

  it('is released once if it was stopped first and presence then shows it still held', async () => {
    const t = await deleted();
    await t.share.stop('self');
    expect(t.released).toEqual([]);
    // The same moment written another way is the same claim.
    t.share.presence('me', undefined, '2026-10-16T00:00:00Z');
    t.share.presence('me', undefined, first);
    await settle();
    expect(t.released).toEqual([first]);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'self' });
  });

  it("another share of this person in presence is not this claim's", async () => {
    const t = await deleted();
    await t.share.stop('self');
    t.share.presence('me', undefined, second);
    await settle();
    expect(t.released).toEqual([]);
  });

  // Two renewals: the resumed share's claim is the one held, and it is
  // released unless its own room is deleted too.
  it('the share claimed again in the new room is released by its own start', async () => {
    const t = await deleted([granted, granted, grant(second)]);
    t.share.connected('general', t.stub);
    t.share.presence('none', over('rotated'));
    await settle();
    expect(t.share.current).toEqual({ kind: 'sharing', audio: true, resumed: true });
    await t.share.stop('self');
    expect(t.released).toEqual([second]);

    const twice = await deleted([granted, granted, grant(second)]);
    twice.share.connected('general', twice.stub);
    twice.share.presence('none', over('rotated'));
    await settle();
    await twice.share.lost(true);
    await twice.share.stop('self');
    expect(twice.released).toEqual([]);
  });

  it('a share started afresh is released, whichever claim conchd answers with', async () => {
    for (const startedAt of [second, first]) {
      const t = await deleted([granted, granted, grant(startedAt), grant(startedAt)]);
      await t.share.stop('self');
      await t.share.start('general', t.stub);
      expect(t.share.current.kind, startedAt).toBe('sharing');
      await t.share.stop('self');
      expect(t.released, startedAt).toEqual([startedAt]);
    }
  });

  // The person's own connection (the desktop's helper) may already be in the
  // renewed room, where the claim made after the picker is then granted.
  it("the companion's claim is released: it may be one granted in the renewed room", async () => {
    for (const end of [(t: Test) => t.share.stop('rotated'), (t: Test) => t.share.lost(true)]) {
      const t = setup([granted, grant(second)]);
      t.share.setCompanion(true);
      await t.share.start('general', t.stub);
      await end(t);
      expect(t.released).toEqual([second]);
    }
  });

  // An answer still on its way when the room goes or the share is stopped.
  describe('and an answer that comes late', () => {
    // While the first claim after a renewal is on its way.
    it.each([
      ['a fresh claim granted after Stop sharing', second, [second]],
      ['the ended claim, in an answer older than its end', first, []],
    ])('%s, on a resume', async (_name, startedAt, released) => {
      const t = await deleted();
      const claim = deferred<ShareClaimResult>();
      t.room.claim = claim;
      t.share.connected('general', t.stub);
      t.share.presence('none', over('rotated'));
      await settle();
      await t.share.stop('self');
      claim.resolve(grant(startedAt));
      await settle();
      expect(t.released).toEqual(released);
      expect(t.share.current).toEqual({ kind: 'idle', ended: 'self' });
    });

    it('a fresh claim granted while the stop still waits for conchd is released too', async () => {
      const t = setup();
      const answers: Deferred<ShareClaimResult>[] = [];
      const releasing = deferred<undefined>();
      const released: string[] = [];
      const share = new ScreenShare({
        claim: () => {
          const answer = deferred<ShareClaimResult>();
          answers.push(answer);
          return answer.promise;
        },
        release: (_channel, startedAt) => {
          released.push(startedAt);
          return releasing.promise;
        },
      }, () => undefined, new FakeClock());
      const started = share.start('general', t.stub);
      answers[0]?.resolve(granted);
      await settle();
      expect(share.current.kind).toBe('publishing');
      const stopped = share.stop('self');
      await settle();
      expect(share.current).toEqual({ kind: 'stopping' });
      answers[1]?.resolve(grant(second));
      await settle();
      releasing.resolve(undefined);
      await Promise.all([started, stopped]);
      expect(released).toEqual([first, second]);
    });

    it.each([
      ['quality change', (t: Test) => t.share.changeQuality({ resolution: '720p', frameRate: 15 })],
      ['reconnect', (t: Test) => t.share.reconnected()],
    ] as const)('on a %s: the fresh claim is released by a stop before or after it, the ended one never', async (_name, ask) => {
      for (const [startedAt, stopFirst, released] of [
        [second, true, [second]],
        [second, false, [second]],
        [first, true, []],
        [first, false, []],
      ] as const) {
        const t = await sharing();
        const claim = deferred<ShareClaimResult>();
        t.room.claim = claim;
        const asked = ask(t);
        await t.share.lost(true);
        if (stopFirst) await t.share.stop('self');
        claim.resolve(grant(startedAt));
        await asked;
        if (!stopFirst) await t.share.stop('self');
        expect(t.released, `${startedAt} ${String(stopFirst)}`).toEqual(released);
      }
    });

    it.each([
      ['quality change', (t: Test) => t.share.changeQuality({ resolution: '720p', frameRate: 15 })],
      ['reconnect', (t: Test) => t.share.reconnected()],
    ] as const)('on a %s, after an ordinary stop: a fresh claim is released, the one released already is not again', async (_name, ask) => {
      for (const [startedAt, released] of [[second, [first, second]], [first, [first]]] as const) {
        const t = await sharing();
        const claim = deferred<ShareClaimResult>();
        t.room.claim = claim;
        const asked = ask(t);
        await t.share.stop('self');
        claim.resolve(grant(startedAt));
        await asked;
        expect(t.released, startedAt).toEqual(released);
        expect(t.share.current).toEqual({ kind: 'idle', ended: 'self' });
      }
    });

    // Presence older than the claim takes it for gone, so the stop asks for
    // nothing; the second claim's answer then says it is still held.
    it('a second share, after one that was released, is let go by a late answer that names it', async () => {
      const t = await sharing(setup([granted, granted, grant(second)]));
      await t.share.stop('self');
      const started = t.share.start('general', t.stub);
      await Promise.resolve();
      const claim = deferred<ShareClaimResult>();
      t.room.claim = claim;
      await settle();
      expect(t.share.current.kind).toBe('publishing');
      t.share.presence('none');
      await t.share.stop('self');
      expect(t.released).toEqual([first]);
      claim.resolve(grant(second));
      await started;
      expect(t.released).toEqual([first, second]);
    });
  });

  // The release crosses the retirement: this page could not have known.
  it.each([
    ['refused', () => Promise.resolve({ ok: false, failure: 'invalid', status: 409, code: 'voice_share_stale' })],
    ['failing', () => Promise.reject(new Error('409'))],
  ])('a release %s because the claim just ended is quiet, and is not sent again', async (_name, answer) => {
    const t = setup();
    const released: string[] = [];
    const states: ShareState[] = [];
    const share = new ScreenShare({
      claim: () => Promise.resolve(granted),
      release: (_channel, startedAt) => {
        released.push(startedAt);
        return answer();
      },
    }, (state) => { states.push(state); }, new FakeClock());
    await share.start('general', t.stub);
    await share.stop('self');
    share.presence('none', over('rotated'));
    await share.lost(true);
    await settle();
    expect(released).toEqual([first]);
    expect(share.current).toEqual({ kind: 'idle', ended: 'self' });
    expect(states.slice(-2)).toEqual([{ kind: 'stopping' }, { kind: 'idle', ended: 'self' }]);
  });
});

// Issue #535: a room renewed while the share is being published (waiting for
// LiveKit's grant), whether a first share or one being resumed, is resumed on
// the next connection like a share renewed while published; any other end is
// as before, and one wait covers every renewal until the share is back.
describe('a room renewed while the share is being published', () => {
  const first = '2026-10-16T00:00:00.000Z';
  const again: ShareClaimResult = { ok: true, value: { principal_id: 7, started_at: '2026-10-16T00:01:00.000Z', audio: true } };
  const third: ShareClaimResult = { ok: true, value: { principal_id: 7, started_at: '2026-10-16T00:02:00.000Z', audio: true } };
  const notAllowed: ShareClaimResult = { ok: false, failure: 'invalid', status: 403, code: 'voice_not_allowed' };
  const ended = (reason: VoiceShareEndReason, startedAt: string): VoiceShareEnded => ({ reason, started_at: startedAt, ended_at: '2026-10-16T00:03:00.000Z' });

  // resumedPublishing: a share renewed once, and claimed again in the new
  // room, where its publish waits for the grant.
  async function resumedPublishing(claims: ShareClaimResult[] = [granted, granted, again, third]) {
    const t = await sharing(setup(claims));
    t.share.presence('me');
    t.share.presence('none', ended('rotated', first));
    await t.share.lost(true);
    const publish = deferred<undefined>();
    t.room.publish = publish;
    t.share.connected('general', t.stub);
    await settle();
    expect(t.share.current).toEqual({ kind: 'publishing' });
    expect(t.calls).toEqual(['keep', 'claim general', 'adopt', 'publish']);
    // The new room's presence shows the share.
    t.share.presence('me');
    t.calls.length = 0;
    // claimed: the claim being published; next: the one claimed to resume it.
    return { ...t, publish, claimed: '2026-10-16T00:01:00.000Z', next: '2026-10-16T00:02:00.000Z' };
  }

  // firstPublishing: a first share, picked and claimed again, whose publish
  // waits for the grant.
  async function firstPublishing(claims: ShareClaimResult[] = [granted, granted, again]) {
    const t = setup(claims);
    const publish = deferred<undefined>();
    t.room.publish = publish;
    void t.share.start('general', t.stub);
    await settle();
    expect(t.share.current).toEqual({ kind: 'publishing' });
    expect(t.calls).toEqual(['claim general', 'pick', 'claim general', 'publish']);
    t.share.presence('me');
    t.calls.length = 0;
    return { ...t, publish, claimed: first, next: '2026-10-16T00:01:00.000Z' };
  }

  const shares = [
    ['a resumed share', resumedPublishing],
    ['a first share', firstPublishing],
  ] as const;

  // The orders the sharer's page can learn of the renewal in: presence
  // saying so while the old room is still up, the room deleted first, or
  // presence saying why while it still shows the share (an older picture),
  // and the publish failing before anything else.
  for (const [what, publishing] of shares) {
    for (const order of ['presence first', 'room deleted first', 'told, then the publish failed'] as const) {
      it(`${what} renewed while it waited for its grant is resumed on the next connection (${order})`, async () => {
        const t = await publishing();
        if (order === 'told, then the publish failed') {
          t.share.presence('me', ended('rotated', t.claimed));
          expect(t.share.current).toEqual({ kind: 'publishing' });
          t.publish.reject(new Error('failed to publish track, insufficient permissions'));
          await settle();
          expect(t.share.current).toEqual({ kind: 'resuming' });
          expect(t.calls).toEqual(['keep']);
        }
        if (order === 'presence first') {
          t.share.presence('none', ended('rotated', t.claimed));
          // Taken off the old connection at once, still capturing: nothing
          // stopped, nothing released (the claim ended with the room).
          expect(t.share.current).toEqual({ kind: 'resuming' });
          expect(t.calls).toEqual(['keep']);
        }
        await t.share.lost(true);
        expect(t.share.current).toEqual({ kind: 'resuming' });
        expect(t.calls).toEqual(['keep']);
        // The publish under way on the old connection fails, as the adapter
        // makes it once the capture is kept: the share still waits to resume.
        t.publish.reject(new Error('voice share taken off this connection'));
        await settle();
        expect(t.share.current).toEqual({ kind: 'resuming' });
        expect(t.calls).toEqual(['keep']);
        t.share.connected('general', t.stub);
        await settle();
        if (order === 'room deleted first') {
          // Only a renewal is resumed: nothing until presence says it was.
          expect(t.calls).toEqual(['keep']);
          t.share.presence('none', ended('rotated', t.claimed));
          await settle();
        }
        expect(t.calls).toEqual(['keep', 'claim general', 'adopt', 'publish']);
        expect(t.share.current).toEqual({ kind: 'sharing', audio: true, resumed: true });
        // The share resumed is the newest claim's.
        await t.share.stop('self');
        expect(t.released).toEqual([t.next]);
      });
    }

    it(`${what} ended any other way while it waited for its grant ends as before`, async () => {
      for (const reason of ['operator', 'access_lost', 'idle', 'left', 'self'] as const) {
        const t = await publishing();
        t.share.presence('none', ended(reason, t.claimed));
        await settle();
        expect(t.calls, reason).toEqual(['stop screen']);
        expect(t.share.current, reason).toEqual({ kind: 'idle', ended: reason === 'left' ? 'lost' : reason });
        t.publish.reject(new Error('refused'));
        await t.share.lost(true);
        t.share.connected('general', t.stub);
        await settle();
        expect(t.calls, reason).toEqual(['stop screen']);
      }

      // The browser's own stop control, and a connection lost without its
      // room being deleted.
      const browser = await publishing();
      browser.share.ended('browser');
      await settle();
      expect(browser.calls).toEqual(['stop screen', 'release general']);
      expect(browser.share.current).toEqual({ kind: 'idle', ended: 'browser' });
      const lost = await publishing();
      await lost.share.lost(false);
      expect(lost.calls).toEqual(['stop screen', 'release general']);
      expect(lost.share.current).toEqual({ kind: 'idle', ended: 'lost' });

      // A publish refused with no renewal said: the share could not start.
      const refused = await publishing();
      refused.publish.reject(new Error('failed to publish track, insufficient permissions'));
      await settle();
      expect(refused.calls.filter((c) => c !== 'stop kept')).toEqual(['stop screen', 'release general']);
      expect(refused.share.current).toEqual({ kind: 'idle', ended: 'failed' });
    });

    it(`${what} renewed while it waited, then refused in the next room or signed out, stops the capture`, async () => {
      for (const [answer, end] of [
        [busy, 'full'],
        [notAllowed, 'failed'],
      ] as const) {
        const t = await publishing(what === 'a first share' ? [granted, granted, answer] : [granted, granted, again, answer]);
        t.share.presence('none', ended('rotated', t.claimed));
        await t.share.lost(true);
        t.share.connected('general', t.stub);
        await settle();
        expect(t.calls, end).toEqual(['keep', 'claim general', 'stop kept']);
        expect(t.share.current, end).toEqual({ kind: 'idle', ended: end });
      }

      const out = await publishing();
      out.share.presence('none', ended('rotated', out.claimed));
      await out.share.lost(true);
      out.share.abandon();
      await settle();
      out.share.connected('general', out.stub);
      await settle();
      expect(out.calls).toEqual(['keep', 'stop kept']);
      expect(out.share.current).toEqual({ kind: 'idle', ended: 'rotated' });
    });

    // Security review of #516 (F1): a capture is never published after stop
    // or leave.
    it(`${what} renewed while it waited, then stopped or left, is never published again`, async () => {
      for (const cause of ['self', 'left'] as const) {
        const t = await publishing();
        t.share.presence('none', ended('rotated', t.claimed));
        await t.share.stop(cause);
        t.publish.reject(new Error('voice share taken off this connection'));
        await t.share.lost(true);
        t.share.connected('general', t.stub);
        await settle();
        expect(t.calls, cause).toEqual(['keep', 'stop kept']);
        expect(t.share.current, cause).toEqual({ kind: 'idle', ended: cause });
      }
    });
  }

  it('one wait covers both renewals: the second carries on with what is left of the first', async () => {
    const t = await sharing(setup([granted, granted, again, third]));
    t.share.presence('me');
    t.share.presence('none', ended('rotated', first));
    await t.share.lost(true);
    t.clock.advance(30_000);
    t.room.publish = deferred();
    t.share.connected('general', t.stub);
    await settle();
    expect(t.share.current).toEqual({ kind: 'publishing' });
    t.clock.advance(10_000);
    t.share.presence('none', ended('rotated', '2026-10-16T00:01:00.000Z'));
    await t.share.lost(true);
    t.clock.advance(resumeLimit - 40_000 - 1);
    await settle();
    expect(t.share.current).toEqual({ kind: 'resuming' });
    t.clock.advance(1);
    await settle();
    expect(t.calls.slice(-2)).toEqual(['keep', 'stop kept']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'rotated' });
  });

  it('a share whose wait ran out while it was being published ends at the next renewal', async () => {
    const t = await sharing(setup([granted, granted, again, third]));
    t.share.presence('me');
    t.share.presence('none', ended('rotated', first));
    await t.share.lost(true);
    t.clock.advance(30_000);
    t.room.publish = deferred();
    t.share.connected('general', t.stub);
    await settle();
    // The wait runs out while the publish waits for the grant: it carries on.
    t.clock.advance(20_000);
    await settle();
    expect(t.share.current).toEqual({ kind: 'publishing' });
    t.share.presence('none', ended('rotated', '2026-10-16T00:01:00.000Z'));
    await settle();
    expect(t.calls.slice(-2)).toEqual(['keep', 'stop kept']);
    expect(t.share.current).toEqual({ kind: 'idle', ended: 'rotated' });
  });

  it('a share back in a room has the whole wait again at its next renewal', async () => {
    const t = await sharing(setup([granted, granted, again, third]));
    t.share.presence('me');
    t.share.presence('none', ended('rotated', first));
    await t.share.lost(true);
    t.clock.advance(40_000);
    t.share.connected('general', t.stub);
    await settle();
    expect(t.share.current).toEqual({ kind: 'sharing', audio: true, resumed: true });
    t.share.presence('me');
    t.share.presence('none', ended('rotated', '2026-10-16T00:01:00.000Z'));
    await t.share.lost(true);
    t.clock.advance(resumeLimit - 1);
    await settle();
    expect(t.share.current).toEqual({ kind: 'resuming' });
    t.share.connected('general', t.stub);
    await settle();
    expect(t.share.current).toEqual({ kind: 'sharing', audio: true, resumed: true });
  });
});

describe('what the page says', () => {
  const browsers: readonly [string, ShareFeatures, RegExp][] = [
    ['Chrome on Windows', { canShare: true, chromium: true, platform: 'windows' }, /tab shares its own sound.*whole system's sound/],
    ['Edge on macOS', { canShare: true, chromium: true, platform: 'mac' }, /only a tab shares its sound.*without sound/],
    ['Chrome on Linux', { canShare: true, chromium: true, platform: 'linux' }, /only a tab shares its sound/],
    ['Chrome on Android', { canShare: true, chromium: true, platform: 'android' }, /No sound: a phone/],
    ['Firefox on Windows', { canShare: true, chromium: false, platform: 'windows' }, /No sound: this browser shares the picture only/],
    ['Safari on macOS', { canShare: true, chromium: false, platform: 'mac' }, /No sound: this browser shares the picture only/],
    ['Safari on iPhone', { canShare: false, chromium: false, platform: 'ios' }, /cannot share a screen.*You can still watch/],
  ];

  it.each(browsers)('says what sound a share will carry before the picker opens: %s', (_name, features, text) => {
    expect(soundNote(features)).toMatch(text);
  });

  // Issue #600: the strip's one line names the same facts as soundNote and
  // ownPageNote, for each of soundNote's cases: whether sound comes, and that
  // a whole screen shows this page. A browser that cannot share says so in
  // full, as it is one sentence and there is nothing about a picker to add.
  it('says the same in one short line: whether sound comes, and that a whole screen shows this page', () => {
    const sound: Record<string, RegExp> = {
      'Chrome on Windows': /^Sharing: a tab or the entire screen carries sound; /,
      'Edge on macOS': /^Sharing: only a tab carries sound; /,
      'Chrome on Linux': /^Sharing: only a tab carries sound; /,
      'Chrome on Android': /^Sharing: the picture only, no sound; /,
      'Firefox on Windows': /^Sharing: the picture only, no sound; /,
      'Safari on macOS': /^Sharing: the picture only, no sound; /,
      'Safari on iPhone': /^This browser cannot share a screen/,
    };
    for (const [name, features] of browsers) {
      const line = shortShareNote(features);
      expect(line, name).toMatch(sound[name] ?? /no such case/);
      if (features.canShare) {
        expect(line, name).toMatch(/a whole screen also shows this page\.$/);
        expect(line.length, `${name}: ${line}`).toBeLessThanOrEqual(90);
      } else {
        expect(line, name).toBe(soundNote(features));
      }
    }
  });

  it('says who else shares and whether their stream has sound', () => {
    expect(othersShareNote('bob', false)).toBe('bob is sharing a screen.');
    expect(othersShareNote('bob', true)).toBe('bob is sharing a screen, with sound.');
  });

  it('warns before the picker opens that a whole screen or this window shows this page, chat included', () => {
    expect(ownPageNote).toBe('Sharing your entire screen or this browser window shows this page too, chat included. Share a tab or another window to keep it out.');
  });

  it('says afterwards whether sound was obtained, with plain guidance for each browser family', () => {
    const chrome: ShareFeatures = { canShare: true, chromium: true, platform: 'linux' };
    const firefox: ShareFeatures = { canShare: true, chromium: false, platform: 'linux' };
    const safari: ShareFeatures = { canShare: true, chromium: false, platform: 'mac' };
    expect(sharedNote(true, chrome)).toBe('You are sharing your screen with sound.');
    expect(sharedNote(false, chrome)).toBe("Sharing without sound. To share sound, share a browser tab and keep 'Share tab audio' on.");
    expect(sharedNote(false, firefox)).toBe("Sharing without sound. This browser can't share sound.");
    expect(sharedNote(false, safari)).toBe("Sharing without sound. This browser can't share sound.");
  });

  it('says when the call is full, and says why every other share ended', () => {
    expect(endedNote('full')).toBe('This call already has 6 streams live.');
    expect(endedNote('server')).toBe('The server ended your share.');
    for (const end of ['self', 'browser', 'left', 'lost', 'server_interrupted', 'cancelled', 'not_connected', 'unavailable', 'failed'] as const) {
      expect(endedNote(end).length, end).toBeGreaterThan(10);
    }
  });
});

describe('reading the browser', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  function as(agent: string, hints: unknown, picker: boolean) {
    vi.stubGlobal('navigator', {
      userAgent: agent,
      userAgentData: hints,
      mediaDevices: picker ? { getDisplayMedia: () => Promise.reject(new Error('not in a test')) } : {},
    });
    return browserFeatures();
  }

  it('finds Chromium and its platform from client hints, and the rest from the user agent', () => {
    expect(as('Mozilla/5.0 (Windows NT 10.0)', { brands: [{ brand: 'Chromium' }, { brand: 'Microsoft Edge' }], platform: 'Windows' }, true)).toEqual({
      canShare: true,
      chromium: true,
      platform: 'windows',
    });
    expect(as('Mozilla/5.0 (X11; Linux x86_64) Gecko/20100101 Firefox/140.0', undefined, true)).toEqual({ canShare: true, chromium: false, platform: 'linux' });
    expect(as('Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)', undefined, false)).toEqual({ canShare: false, chromium: false, platform: 'ios' });
    expect(as('Mozilla/5.0 (Linux; Android 15)', { brands: [{ brand: 'Chromium' }], platform: 'Android' }, true).platform).toBe('android');
  });
});

describe('the cause of a share that did not start (issue #1582)', () => {
  // The shapes the desktop's picker gives getDisplayMedia: main refusing (no
  // allowance, no grant) is NotAllowedError; the person cancelling the picker
  // is AbortError. Neither changes `ended`.
  it.each([
    ['NotAllowedError', 'Not allowed', { kind: 'idle', ended: 'cancelled', cause: 'denied' }],
    ['AbortError', 'The user aborted a request', { kind: 'idle', ended: 'cancelled' }],
  ] as const)('a pick that failed as %s', async (name, message, expected) => {
    const t = setup();
    const refusing: ShareRoom = { ...t.stub, pickScreen: () => Promise.reject(Object.assign(new Error(message), { name })) };
    await t.share.start('general', refusing);
    expect(t.share.current).toEqual(expected);
  });

  // On the desktop companion every failure but the cancelled picker is a
  // screen that could not be captured; the browser's are as above.
  it.each([
    ['NotAllowedError', 'denied'],
    ['NotReadableError', 'denied'],
    ['DeviceUnsupportedError', 'denied'],
    ['NotFoundError', 'denied'],
    ['AbortError', undefined],
  ] as const)('on the companion, a pick that failed as %s has cause %s', async (name, cause) => {
    const t = setup();
    t.share.setCompanion(true);
    const failing: ShareRoom = { ...t.stub, pickScreen: () => Promise.reject(Object.assign(new Error('x'), { name })) };
    await t.share.start('general', failing);
    expect(t.share.current).toEqual(cause === undefined ? { kind: 'idle', ended: 'cancelled' } : { kind: 'idle', ended: 'cancelled', cause });
    expect(pickCause(Object.assign(new Error('x'), { name }), true)).toBe(cause);
  });

  it('on the companion, a rejection that is no Error is a screen that could not be captured; in the browser it says nothing', () => {
    expect(pickCause('x', true)).toBe('denied');
    expect(pickCause('x')).toBeUndefined();
  });

  it('no other pick failure carries a cause, and a non-error carries none', () => {
    expect(pickCause(Object.assign(new Error('Aborted'), { name: 'AbortError' }))).toBeUndefined();
    expect(pickCause(Object.assign(new Error('x'), { name: 'NotFoundError' }))).toBeUndefined();
    expect(pickCause(Object.assign(new Error('x'), { name: 'NotSupportedError' }))).toBeUndefined();
    expect(pickCause(new Error('NotAllowedError'))).toBeUndefined();
    expect(pickCause('x')).toBeUndefined();
  });
});
