// The volumes store (issue #3575): what plays, what is saved and when, against
// a fake of the two routes that replaces the whole document, as conchd does,
// and a clock the test moves. No network, no browser.
import { beforeEach, describe, expect, it } from 'vitest';
import type { ApiResult } from '../api';
import { voicePreferencesV1, type VoicePreferencesV1, type VoiceVolumeV1 } from '../schema/generated';
import { FakeClock } from './fakes';
import { freshFor, PersonVolumes, quickSaves, readyWait, restDelay, saveSpacing, unreadWords } from './volumes';

type Refusal = Extract<ApiResult<never>, { readonly ok: false }>;
const offline: Refusal = { ok: false, failure: 'network' };
const notOwn: Refusal = { ok: false, failure: 'invalid', status: 403, code: 'own_sign_in_required' };

const alice = 3;
const bob = 5;
const carol = 8;
const me = 7;

// The account's document on the server, which normalises what it is given and
// answers what it holds. gate, while set, holds every answer.
class Server {
  document: VoiceVolumeV1[] = [];
  reads = 0;
  writes: VoicePreferencesV1[] = [];
  refuseRead: Refusal | null = null;
  refuseWrite: Refusal | null = null;
  gate: Promise<void> | null = null;
  read = async (): Promise<ApiResult<VoicePreferencesV1>> => {
    this.reads++;
    const answer: ApiResult<VoicePreferencesV1> = this.refuseRead ?? { ok: true, value: { volumes: [...this.document] } };
    await this.gate;
    return answer;
  };
  write = async (preferences: VoicePreferencesV1): Promise<ApiResult<VoicePreferencesV1>> => {
    expect(voicePreferencesV1(preferences)).toEqual([]);
    this.writes.push(preferences);
    if (this.refuseWrite === null) this.document = preferences.volumes.filter((v) => v.volume_percent !== 100).sort((a, b) => a.principal_id - b.principal_id);
    const answer: ApiResult<VoicePreferencesV1> = this.refuseWrite ?? { ok: true, value: { volumes: [...this.document] } };
    await this.gate;
    return answer;
  };
}

const settle = async () => {
  for (let i = 0; i < 20; i++) await Promise.resolve();
};

let clock: FakeClock;
let server: Server;

// A page: what it plays is the last map it was told.
function page(from: Server = server) {
  let plays: ReadonlyMap<number, number> = new Map();
  const volumes = new PersonVolumes({ clock, now: () => clock.now, read: () => from.read(), write: (p) => from.write(p), apply: (all) => { plays = all; } });
  return { volumes, of: (id: number) => plays.get(id) ?? 1, plays: () => plays };
}

async function signedIn(from: Server = server) {
  const p = page(from);
  p.volumes.use(me, 'server');
  p.volumes.setBlocked(new Set(), true);
  await settle();
  return p;
}

async function pass(ms: number) {
  clock.advance(ms);
  await settle();
}

const entry = (principal_id: number, volume_percent: number, unmute_percent?: number): VoiceVolumeV1 => ({ principal_id, volume_percent, ...(unmute_percent === undefined ? {} : { unmute_percent }) });

beforeEach(() => {
  clock = new FakeClock();
  clock.now = 1_000_000;
  server = new Server();
});

describe('what plays', () => {
  it('is what is saved, whoever is in the room', async () => {
    server.document = [entry(alice, 0, 60), entry(bob, 33)];
    const p = await signedIn();
    expect([p.of(alice), p.of(bob), p.of(carol)]).toEqual([0, 0.33, 1]);
    expect(p.volumes.note()).toBeNull();
    expect(server.writes).toEqual([]);
  });

  it.each<[string, readonly VoiceVolumeV1[], number]>([
    ['full volume', [], 1],
    ['a volume turned down', [entry(alice, 60)], 0.6],
  ])('an unmute returns to %s from before the mute', async (_what, document, before) => {
    server.document = [...document];
    const p = await signedIn();
    p.volumes.setMuted(alice, true);
    expect(p.of(alice)).toBe(0);
    await settle();
    expect(server.document).toEqual([before === 1 ? entry(alice, 0) : entry(alice, 0, 60)]);
    // In another browser, which only has what is saved.
    const other = await signedIn();
    expect(other.of(alice)).toBe(0);
    other.volumes.setMuted(alice, false);
    expect(other.of(alice)).toBe(before);
    await settle();
    expect(server.document).toEqual(document);
  });

  it('a slider taken to 0 is a mute, and an unmute returns to where it was before it moved', async () => {
    server.document = [entry(alice, 60)];
    const p = await signedIn();
    for (const v of [0.55, 0.3, 0.05, 0]) p.volumes.setVolume(alice, v);
    expect(p.of(alice)).toBe(0);
    await pass(restDelay);
    expect(server.document).toEqual([entry(alice, 0, 60)]);
    p.volumes.setMuted(alice, false);
    expect(p.of(alice)).toBe(0.6);
  });

  it('a slider moved up from a mute ends the mute at that volume', async () => {
    server.document = [entry(alice, 0, 60)];
    const p = await signedIn();
    p.volumes.setVolume(alice, 0.25);
    expect(p.of(alice)).toBe(0.25);
    await pass(restDelay);
    expect(server.document).toEqual([entry(alice, 25)]);
  });

  it('is kept between 0 and 1', async () => {
    const p = await signedIn();
    p.volumes.setVolume(alice, -1);
    p.volumes.setVolume(bob, 7);
    p.volumes.setVolume(carol, Number.NaN);
    expect([p.of(alice), p.of(bob), p.of(carol)]).toEqual([0, 1, 1]);
  });
});

describe('a block', () => {
  it('silences whatever is saved, is not saved, and lifted leaves what was saved, a mute included', async () => {
    server.document = [entry(alice, 40), entry(bob, 0, 60)];
    const p = await signedIn();
    p.volumes.setBlocked(new Set([alice, bob, carol]), true);
    expect([p.of(alice), p.of(bob), p.of(carol)]).toEqual([0, 0, 0]);
    p.volumes.setBlocked(new Set(), true);
    expect([p.of(alice), p.of(bob), p.of(carol)]).toEqual([0.4, 0, 1]);
    await pass(60_000);
    expect(server.writes).toEqual([]);
  });

  it('is lifted for this page by Unmute, which saves nothing, until muted or blocked again', async () => {
    const p = await signedIn();
    p.volumes.setBlocked(new Set([carol]), true);
    p.volumes.setMuted(carol, false);
    expect(p.of(carol)).toBe(1);
    // The list read again, still with them on it: the choice stays.
    p.volumes.setBlocked(new Set([carol]), true);
    expect(p.of(carol)).toBe(1);
    p.volumes.setMuted(carol, true);
    expect(p.of(carol)).toBe(0);
    p.volumes.setMuted(carol, false);
    p.volumes.setBlocked(new Set(), true);
    p.volumes.setBlocked(new Set([carol]), true);
    expect(p.of(carol)).toBe(0);
    await pass(60_000);
    expect(server.document).toEqual([]);
  });

  it('with a mute saved too, Unmute ends both, and the slider back at 0 saves no mute', async () => {
    server.document = [entry(carol, 0, 60)];
    const p = await signedIn();
    p.volumes.setBlocked(new Set([carol]), true);
    p.volumes.setMuted(carol, false);
    expect(p.of(carol)).toBe(0.6);
    await settle();
    expect(server.document).toEqual([entry(carol, 60)]);
    for (const v of [0.3, 0.05, 0]) p.volumes.setVolume(carol, v);
    expect(p.of(carol)).toBe(0);
    await pass(60_000);
    expect(server.document).toEqual([entry(carol, 60)]);
  });
});

describe('saving', () => {
  it('sends a dragged slider once, when it rests', async () => {
    const p = await signedIn();
    for (let v = 95; v >= 40; v -= 5) {
      p.volumes.setVolume(alice, v / 100);
      expect(p.of(alice)).toBe(v / 100);
      await pass(100);
    }
    expect(server.writes).toHaveLength(0);
    await pass(restDelay);
    expect(server.writes).toEqual([{ volumes: [entry(alice, 40)] }]);
    await pass(60_000);
    expect(server.writes).toHaveLength(1);
  });

  it('stays well inside 60 writes in any 10 minutes, whatever is pressed, and ends with the last press saved', async () => {
    const p = await signedIn();
    const at: number[] = [];
    let muted = false;
    for (let ms = 0; ms < 1_200_000; ms += 500) {
      muted = !muted;
      p.volumes.setMuted(alice, muted);
      const before = server.writes.length;
      await pass(500);
      for (let i = before; i < server.writes.length; i++) at.push(clock.now);
    }
    const busiest = Math.max(...at.map((from) => at.filter((t) => t >= from && t < from + 600_000).length));
    expect(busiest).toBeGreaterThan(quickSaves);
    expect(busiest).toBeLessThanOrEqual(50);
    p.volumes.setMuted(alice, !muted);
    await pass(60_000);
    expect(server.document).toEqual(muted ? [] : [entry(alice, 0)]);
  });

  it('a change made while one is being saved is saved after it', async () => {
    const p = await signedIn();
    let open: () => void = () => undefined;
    server.gate = new Promise((resolve) => { open = resolve; });
    p.volumes.setMuted(alice, true);
    await settle();
    p.volumes.setMuted(alice, false);
    p.volumes.setMuted(bob, true);
    server.gate = null;
    open();
    await settle();
    expect([p.of(alice), p.of(bob)]).toEqual([1, 0]);
    await pass(saveSpacing);
    expect([p.of(alice), p.of(bob)]).toEqual([1, 0]);
    expect(server.document).toEqual([entry(bob, 0)]);
  });

  it('writes nothing where the server already has it', async () => {
    const p = await signedIn();
    server.document = [entry(alice, 0)];
    p.volumes.setMuted(alice, true);
    await settle();
    expect(server.writes).toEqual([]);
    expect(p.of(alice)).toBe(0);
  });

  it('over the limit of the document it sends nothing, holds the mute and says so', async () => {
    server.document = Array.from({ length: 500 }, (_, i) => entry(1000 + i, 0));
    const p = await signedIn();
    p.volumes.setMuted(alice, true);
    await pass(600_000);
    expect(server.writes).toEqual([]);
    expect(p.of(alice)).toBe(0);
    expect(p.volumes.note()).toContain('already keeps 500 volumes');
    p.volumes.setMuted(1000, false);
    await pass(60_000);
    expect(server.document).toHaveLength(500);
    expect(p.volumes.note()).toBeNull();
  });
});

describe('two devices', () => {
  it('keep each other’s changes, made to other people since the last read', async () => {
    server.document = [entry(carol, 35)];
    const a = await signedIn();
    const b = await signedIn();
    a.volumes.setMuted(alice, true);
    await settle();
    b.volumes.setMuted(bob, true);
    await settle();
    expect(server.document).toEqual([entry(alice, 0), entry(bob, 0), entry(carol, 35)]);
    // b read a's change on the way; a hears of b's at its next join.
    expect(b.of(alice)).toBe(0);
    expect(a.of(bob)).toBe(1);
    clock.now += freshFor;
    await a.volumes.ready();
    expect(a.of(bob)).toBe(0);
  });

  // The documented limit: nothing tells the server which document a write
  // began from. What is lost is one device's one change; what a page shows is
  // still what it plays.
  it('that write within the same moment lose the earlier write’s change, and no page shows a mute it does not play', async () => {
    const a = await signedIn();
    const b = await signedIn();
    let open: () => void = () => undefined;
    server.gate = new Promise((resolve) => { open = resolve; });
    a.volumes.setMuted(alice, true);
    b.volumes.setMuted(bob, true);
    await settle();
    server.gate = null;
    open();
    await settle();
    expect(server.document).toHaveLength(1);
    expect(server.document).toEqual([entry(bob, 0)]);
    expect(a.of(alice)).toBe(0);
    clock.now += freshFor;
    await a.volumes.ready();
    expect(a.of(alice)).toBe(1);
  });
});

describe('when it cannot be saved or read', () => {
  it('holds the mute here, says so, tries again and stops saying so', async () => {
    const p = await signedIn();
    server.refuseRead = offline;
    p.volumes.setMuted(alice, true);
    await settle();
    expect(p.of(alice)).toBe(0);
    expect(p.volumes.note()).toMatch(/^Not saved yet/);
    await pass(5_000);
    expect(p.volumes.note()).toMatch(/^Not saved yet/);
    server.refuseRead = null;
    server.refuseWrite = { ok: false, failure: 'invalid', status: 503 };
    await pass(10_000);
    expect(p.volumes.note()).toMatch(/^Not saved yet/);
    server.refuseWrite = null;
    await pass(20_000);
    expect(p.volumes.note()).toBeNull();
    expect(p.of(alice)).toBe(0);
    expect(server.document).toEqual([entry(alice, 0)]);
  });

  it('waits as long as the server asks after a limit', async () => {
    const p = await signedIn();
    server.refuseWrite = { ok: false, failure: 'invalid', status: 429, code: 'rate_limited', retryAfter: 90 };
    p.volumes.setMuted(alice, true);
    await settle();
    await pass(89_000);
    expect(server.writes).toHaveLength(1);
    await pass(1_000);
    expect(server.writes).toHaveLength(2);
  });

  it('a sign-in that is not one’s own is asked once and never again; the mute holds and is said not to be saved', async () => {
    server.refuseRead = notOwn;
    const p = await signedIn();
    expect(p.volumes.note()).toBeNull();
    p.volumes.setMuted(alice, true);
    expect(p.of(alice)).toBe(0);
    expect(p.volumes.note()).toContain('this sign-in was made for you');
    clock.now += freshFor;
    await p.volumes.ready();
    await pass(3_600_000);
    expect(server.reads).toBe(1);
    expect(server.writes).toEqual([]);
    // Taken back, there is nothing unsaved.
    p.volumes.setMuted(alice, false);
    expect(p.volumes.note()).toBeNull();
  });

  it('a sign-in the page knows was made by another is not asked at all, and still starts with blocked people silent', async () => {
    const p = page();
    p.volumes.use(me, 'own_sign_in');
    let ready = false;
    void p.volumes.ready().then(() => { ready = true; });
    await settle();
    expect(ready).toBe(false);
    p.volumes.setBlocked(new Set([bob]), true);
    await settle();
    expect(ready).toBe(true);
    expect(p.of(bob)).toBe(0);
    p.volumes.setMuted(alice, true);
    expect(p.volumes.note()).toContain('this sign-in was made for you');
    await pass(60_000);
    expect(server.reads).toBe(0);
  });

  it('a refusal that would be the same again is not tried again', async () => {
    const p = await signedIn();
    server.refuseWrite = { ok: false, failure: 'invalid', status: 400, code: 'invalid_request' };
    p.volumes.setMuted(alice, true);
    await pass(3_600_000);
    expect(server.writes).toHaveLength(1);
    expect(p.of(alice)).toBe(0);
    expect(p.volumes.note()).toBe('Not saved: your mutes and volumes hold on this page only.');
  });

  it('a guest’s hold on the page, with nothing asked of the server', async () => {
    const p = page();
    p.volumes.use(me, 'guest');
    await p.volumes.ready();
    p.volumes.setVolume(alice, 0.6);
    await pass(restDelay);
    p.volumes.setMuted(alice, true);
    p.volumes.setMuted(alice, false);
    expect(p.of(alice)).toBe(0.6);
    expect(p.volumes.note()).toContain('guest');
    await pass(60_000);
    expect(server.reads).toBe(0);
  });

  it('says that the saved ones could not be read, until they are', async () => {
    server.document = [entry(alice, 0)];
    server.refuseRead = offline;
    const p = await signedIn();
    expect(p.volumes.note()).toBe(unreadWords);
    expect(p.of(alice)).toBe(1);
    server.refuseRead = null;
    await pass(5_000);
    expect(p.volumes.note()).toBeNull();
    expect(p.of(alice)).toBe(0);
  });
});

describe('a join', () => {
  it('waits for the saved volumes and the block list, and not for long', async () => {
    server.document = [entry(alice, 0)];
    let open: () => void = () => undefined;
    server.gate = new Promise((resolve) => { open = resolve; });
    const p = page();
    p.volumes.use(me, 'server');
    let ready = false;
    void p.volumes.ready().then(() => { ready = true; });
    await pass(readyWait / 2);
    open();
    await settle();
    expect(p.of(alice)).toBe(0);
    expect(ready).toBe(false);
    p.volumes.setBlocked(new Set([bob]), true);
    await settle();
    expect(ready).toBe(true);
    expect(p.of(bob)).toBe(0);
  });

  it('goes ahead without an answer after a while, saying so, and applies it when it comes', async () => {
    server.document = [entry(alice, 0)];
    let open: () => void = () => undefined;
    server.gate = new Promise((resolve) => { open = resolve; });
    const p = page();
    p.volumes.use(me, 'server');
    let ready = false;
    void p.volumes.ready().then(() => { ready = true; });
    await pass(readyWait);
    expect(ready).toBe(true);
    expect(p.volumes.note()).toBe(unreadWords);
    open();
    await settle();
    expect(p.of(alice)).toBe(0);
    expect(p.volumes.note()).toBeNull();
  });

  it('reads again what another device may have changed, but not at every try', async () => {
    const p = await signedIn();
    await p.volumes.ready();
    expect(server.reads).toBe(1);
    clock.now += freshFor;
    server.document = [entry(alice, 0)];
    await p.volumes.ready();
    expect(server.reads).toBe(2);
    expect(p.of(alice)).toBe(0);
  });
});

describe('another account', () => {
  it('starts with its own volumes, and gets nothing of the last one’s, saved or not', async () => {
    server.document = [entry(alice, 0)];
    const p = await signedIn();
    p.volumes.setBlocked(new Set([carol]), true);
    let open: () => void = () => undefined;
    server.gate = new Promise((resolve) => { open = resolve; });
    p.volumes.setMuted(bob, true);
    await settle();
    p.volumes.use(null, 'guest');
    p.volumes.setMuted(alice, false);
    server.document = [entry(9, 50)];
    server.gate = null;
    p.volumes.use(11, 'server');
    expect(p.plays().size).toBe(0);
    open();
    await settle();
    await pass(60_000);
    expect([...p.plays()]).toEqual([[9, 0.5]]);
    expect(p.volumes.note()).toBeNull();
    expect(server.writes).toEqual([]);
  });

  it('gets nothing of the last one’s from a read still under way', async () => {
    server.document = [entry(alice, 0)];
    let open: () => void = () => undefined;
    server.gate = new Promise((resolve) => { open = resolve; });
    const p = page();
    p.volumes.use(me, 'server');
    await settle();
    server.gate = null;
    server.document = [entry(9, 50)];
    p.volumes.use(11, 'server');
    await settle();
    open();
    await settle();
    expect([...p.plays()]).toEqual([[9, 0.5]]);
  });

  it('signing out raises nobody: the room ends as it played', async () => {
    server.document = [entry(alice, 0)];
    const p = await signedIn();
    p.volumes.use(null, 'guest');
    expect(p.of(alice)).toBe(0);
  });
});
