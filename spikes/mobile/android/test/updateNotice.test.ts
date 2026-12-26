// Input: release fixtures, fake transport, clock, preferences and activity.
// Output: assertions for the update notice. Owns the network-free tests for
// release selection, bounded checks, scheduling and dismissal (#2955).
import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import {
  compareTags,
  fetchReleases,
  FIRST_CHECK_MS,
  INTERVAL_MS,
  MAX_BYTES,
  parseReleases,
  releaseTag,
  select,
  tagPage,
  TIMEOUT_MS,
  updateActivity,
  UpdateNotice,
  type Fetch,
  type UpdatePreferences,
} from '../src/logic/updateNotice';
import { FakeClock, settle } from './fakes';

const release = (tag: unknown, overrides: Record<string, unknown> = {}) => ({ tag_name: tag, draft: false, prerelease: true, ...overrides });
const body = (value: unknown) => {
  const text = JSON.stringify(value);
  return { text, bytes: Buffer.byteLength(text) };
};

describe('release tags and pages', () => {
  for (const tag of ['v1.2.3', 'v0.1.0-alpha.31', 'v10.20.30-rc.1.2']) {
    it(`accepts ${tag}`, () => assert.equal(releaseTag(tag), tag));
  }

  for (const tag of [null, 5, '', '1.2.3', 'v01.2.3', 'v1.2', 'v1.2.3+build', 'v1.2.3-alpha..1', 'v1.2.3/../../x', 'v1.2.3?x=1', 'v1.2.3\n', 'v0.0.0-dev', 'v0.0.0', 'v1.2.3-dirty', `v1.2.3-${'a'.repeat(64)}`, '<script>']) {
    it(`refuses ${JSON.stringify(tag)}`, () => assert.equal(releaseTag(tag), null));
  }

  it('orders tags as versions, a pre-release below its release', () => {
    const sorted = ['v0.1.0-alpha.2', 'v0.1.0-alpha.10', 'v0.1.0-alpha.beta', 'v0.1.0-beta', 'v0.1.0', 'v0.2.0', 'v0.10.0', 'v1.0.0'];
    assert.deepEqual([...sorted].reverse().sort(compareTags), sorted);
    assert.equal(compareTags('v1.0.0', 'v1.0.0'), 0);
  });

  it('builds a tag page only from the fixed prefix and a checked tag', () => {
    assert.equal(tagPage('v0.1.0-alpha.32'), 'https://github.com/njdaniel/conch/releases/tag/v0.1.0-alpha.32');
    for (const bad of ['v1.2.3/../../evil', 'https://evil.example/', 'v1.2.3#x']) assert.equal(tagPage(bad), null);
  });
});

describe('reading and selecting releases', () => {
  it('only reads tag_name, draft and prerelease and skips bad entries', () => {
    const list = parseReleases(JSON.stringify([
      release('v1.2.3', { name: '<script>', body: 'text', html_url: 'https://evil.example', assets: [{ url: 'https://evil.example' }], prerelease: false }),
      release('v1.2.4', { draft: true }),
      release('v1.2.5', { draft: 'false' }),
      release('v1.2.6', { prerelease: 'true' }),
      release('v1.2.7/../../x'),
      release(null), null, [], 20,
    ]));
    assert.deepEqual(list, [{ tag: 'v1.2.3', prerelease: false }]);
  });

  for (const [name, text] of [['broken JSON', '['], ['rate limit object', '{"message":"API rate limit exceeded"}'], ['oversized list', JSON.stringify(Array(101).fill(null))]] as const) {
    it(`reads ${name} as unknown`, () => assert.equal(parseReleases(text), null));
  }

  const list = [release('v0.1.0-alpha.33'), release('v0.1.0-alpha.31'), release('v0.1.0-alpha.32'), release('v0.1.0-alpha.99', { draft: true })];
  for (const [running, expected] of [['v0.1.0-alpha.30', 'v0.1.0-alpha.33'], ['v0.1.0-alpha.33', null], ['v0.1.0', null], ['v0.0.1', 'v0.1.0-alpha.33']] as const) {
    it(`selects ${expected ?? 'no update'} for ${running}`, () => assert.equal(select(parseReleases(body(list).text) ?? [], running), expected));
  }
});

describe('bounded fetch', () => {
  it('passes the limits to the transport and accepts a body at the cap', async () => {
    const clock = new FakeClock();
    const text = '[]'.padEnd(MAX_BYTES);
    const fetch: Fetch = async (signal, maxBytes, timeoutMs) => {
      assert.equal(signal.aborted, false);
      assert.equal(maxBytes, MAX_BYTES);
      assert.equal(timeoutMs, TIMEOUT_MS);
      return { text, bytes: MAX_BYTES };
    };
    assert.deepEqual(await fetchReleases(fetch, clock), []);
    assert.equal(clock.pending, 0);
  });

  const failures: ReadonlyArray<readonly [string, Fetch]> = [
    ['body too large', async () => ({ text: '[]', bytes: MAX_BYTES + 1 })],
    ['no response', async () => null],
    ['network failure', async () => { throw new TypeError('fetch failed'); }],
    ['bad JSON', async () => ({ text: '{', bytes: 1 })],
  ];
  for (const [name, fetch] of failures) {
    it(`reads ${name} as unknown`, async () => assert.equal(await fetchReleases(fetch, new FakeClock()), null));
  }

  it('gives up after the timeout and aborts the request', async () => {
    const clock = new FakeClock();
    let signal: AbortSignal | undefined;
    const fetch: Fetch = (given) => {
      signal = given;
      return new Promise(() => undefined);
    };
    const result = fetchReleases(fetch, clock);
    clock.advance(TIMEOUT_MS - 1);
    assert.equal(signal?.aborted, false);
    clock.advance(1);
    assert.equal(await result, null);
    assert.equal(signal?.aborted, true);
    assert.equal(clock.pending, 0);
  });
});

function rig(running = 'v0.1.0-alpha.31', saved: UpdatePreferences = { enabled: true, dismissed: null }) {
  const clock = new FakeClock();
  const state = { saved, fetch: (async () => body([release('v0.1.0-alpha.32'), release('v0.1.0-alpha.33')])) as Fetch };
  const requests: AbortSignal[] = [];
  const opened: string[] = [];
  const logs: string[] = [];
  const notice = new UpdateNotice({
    running,
    fetch: (signal, maxBytes, timeoutMs) => {
      requests.push(signal);
      return state.fetch(signal, maxBytes, timeoutMs);
    },
    clock,
    now: () => clock.now,
    open: async (url) => { opened.push(url); },
    save: (prefs) => { state.saved = prefs; },
    log: (message) => { logs.push(message); },
  }, state.saved);
  const advance = async (ms: number) => {
    clock.advance(ms);
    await settle();
  };
  return { advance, notice, requests, opened, logs, state, clock };
}

describe('the notice', () => {
  const activity = [
    ['active', [], false, true, false],
    ['active', ['interruption'], false, true, true],
    ['active', [], true, true, true],
    ['active', ['stopped'], false, false, false],
    ['active', ['lock'], false, false, false],
    ['inactive', [], false, false, false],
    ['background', [], false, false, false],
  ] as const;
  for (const [appState, reasons, voiceRoom, foreground, busy] of activity) {
    it(`derives notice activity from ${appState}, ${reasons.join(', ') || 'no block'} and ${voiceRoom ? 'a voice room' : 'no voice room'}`, () => {
      assert.deepEqual(updateActivity(appState, reasons, voiceRoom), { foreground, busy });
    });
  }

  it('checks shortly after startup and every six hours in the foreground', async () => {
    const r = rig();
    r.notice.activityChanged(true, false);
    await r.advance(FIRST_CHECK_MS - 1);
    assert.equal(r.requests.length, 0);
    await r.advance(1);
    assert.equal(r.requests.length, 1);
    assert.equal(r.notice.get().tag, 'v0.1.0-alpha.33');
    await r.advance(INTERVAL_MS);
    assert.equal(r.requests.length, 2);
    r.notice.activityChanged(false, false);
    assert.equal(r.notice.get().tag, null);
    assert.equal(r.clock.pending, 0);
    await r.advance(3 * INTERVAL_MS);
    assert.equal(r.requests.length, 2);
    r.notice.activityChanged(true, false);
    await r.advance(0);
    assert.equal(r.requests.length, 3);
  });

  it('aborts on backgrounding and ignores the interrupted answer', async () => {
    const r = rig();
    r.state.fetch = () => new Promise((resolve) => {
      r.notice.activityChanged(false, false);
      resolve(body([release('v0.1.0-alpha.99')]));
    });
    r.notice.activityChanged(true, false);
    await r.advance(FIRST_CHECK_MS);
    assert.equal(r.requests[0]?.aborted, true);
    assert.equal(r.notice.get().status, 'unknown');
    assert.equal(r.clock.pending, 0);
  });

  for (const running of ['0.0.0', '0.0.0-dev+abc1234', 'v0.0.0-dev']) {
    it(`never checks a development build (${running})`, async () => {
      const r = rig(running);
      r.notice.activityChanged(true, false);
      await r.advance(INTERVAL_MS);
      assert.equal(r.requests.length, 0);
      assert.equal(r.notice.get().status, 'off');
    });
  }

  it('persists the setting, stops checking when off, and schedules after turning on', async () => {
    const r = rig();
    r.notice.activityChanged(true, false);
    await r.advance(FIRST_CHECK_MS);
    r.notice.setEnabled(false);
    assert.equal(r.notice.get().tag, null);
    assert.equal(r.clock.pending, 0);
    const restarted = rig(undefined, r.state.saved);
    restarted.notice.activityChanged(true, false);
    await restarted.advance(INTERVAL_MS);
    assert.equal(restarted.requests.length, 0);
    restarted.notice.setEnabled(true);
    await restarted.advance(FIRST_CHECK_MS);
    assert.equal(restarted.requests.length, 1);
    assert.equal(restarted.notice.get().tag, 'v0.1.0-alpha.33');
  });

  it('a failure hides a previously available release and logs unknown', async () => {
    const r = rig();
    r.notice.activityChanged(true, false);
    await r.advance(FIRST_CHECK_MS);
    assert.equal(r.notice.get().status, 'available');
    r.state.fetch = async () => null;
    await r.advance(INTERVAL_MS);
    assert.equal(r.notice.get().status, 'unknown');
    assert.equal(r.notice.get().tag, null);
    assert.match(r.logs[0] ?? '', /unknown/);
  });

  it('holds a notice while media is busy and shows it when the session ends', async () => {
    const r = rig();
    r.notice.activityChanged(true, true);
    await r.advance(FIRST_CHECK_MS);
    assert.equal(r.notice.get().status, 'available');
    assert.equal(r.notice.get().tag, null);
    await r.notice.open('v0.1.0-alpha.33');
    assert.deepEqual(r.opened, []);
    r.notice.activityChanged(true, false);
    assert.equal(r.notice.get().tag, 'v0.1.0-alpha.33');
    await r.notice.open('v0.1.0-alpha.32');
    await r.notice.open('v0.1.0-alpha.33');
    assert.deepEqual(r.opened, ['https://github.com/njdaniel/conch/releases/tag/v0.1.0-alpha.33']);
    assert.equal(r.requests.length, 1);
  });

  it('keeps dismissal after restart and waits for a strictly newer tag', async () => {
    const r = rig();
    r.notice.activityChanged(true, false);
    await r.advance(FIRST_CHECK_MS);
    r.notice.dismiss('v0.1.0-alpha.33');
    assert.equal(r.notice.get().tag, null);
    const restarted = rig(undefined, r.state.saved);
    restarted.notice.activityChanged(true, false);
    await restarted.advance(FIRST_CHECK_MS);
    assert.equal(restarted.notice.get().tag, null);
    restarted.state.fetch = async () => body([release('v0.1.0-alpha.32')]);
    await restarted.advance(INTERVAL_MS);
    assert.equal(restarted.notice.get().tag, null);
    restarted.state.fetch = async () => body([release('v0.1.0-alpha.34')]);
    await restarted.advance(INTERVAL_MS);
    assert.equal(restarted.notice.get().tag, 'v0.1.0-alpha.34');
  });
});
