// The "update available" notice (issue #2905) over a fake fetch and a fake
// clock: nothing here reaches GitHub or waits for real time. GitHub's answers
// are hostile where it matters: odd tags, injected fields, a redirect, an
// oversized body, a rate-limit 403, no answer at all.
import { describe, expect, it } from 'vitest';

import type { UpgradeView } from '../../../web/src/platform/desktop/bridge.ts';
import { UPGRADE_EVENTS } from '../../shared/bridge-names.ts';
import { DocumentGate } from '../../main/document.ts';
import {
  compareTags,
  deliverUpgrade,
  fetchReleases,
  FIRST_CHECK_MS,
  INTERVAL_MS,
  JITTER_MS,
  MAX_BYTES,
  parseReleases,
  RELEASES_API,
  RELEASES_PAGE,
  releaseTag,
  select,
  tagPage,
  TIMEOUT_MS,
  UpdateNotice,
  type Fetch,
} from '../../main/update-notice.ts';

// A clock whose after() callbacks run when advanced.
class FakeClock {
  #timers = new Map<number, { fn: () => void; at: number }>();
  #next = 0;
  now = 0;
  after = (fn: () => void, ms: number): (() => void) => {
    const id = this.#next++;
    this.#timers.set(id, { fn, at: this.now + ms });
    return () => {
      this.#timers.delete(id);
    };
  };
  advance(ms: number): void {
    const end = this.now + ms;
    for (;;) {
      const due = [...this.#timers.entries()].filter(([, t]) => t.at <= end).sort((a, b) => a[1].at - b[1].at)[0];
      if (due === undefined) break;
      this.#timers.delete(due[0]);
      this.now = due[1].at;
      due[1].fn();
    }
    this.now = end;
  }
  get pending(): readonly number[] {
    return [...this.#timers.values()].map((t) => t.at - this.now).sort((a, b) => a - b);
  }
}

const release = (tag: unknown, over: Record<string, unknown> = {}) => ({ tag_name: tag, draft: false, prerelease: true, ...over });
const json = (body: unknown, init: ResponseInit = {}) => new Response(JSON.stringify(body), { status: 200, headers: { 'content-type': 'application/json' }, ...init });

// A fetch that answers from a function and records what it was asked.
function fakeFetch(answer: () => Promise<Response> | Response) {
  const asked: { url: string; init: RequestInit }[] = [];
  const fetch: Fetch = (url, init) => {
    asked.push({ url, init });
    return Promise.resolve(answer());
  };
  return { fetch, asked };
}

const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

describe('the release tag', () => {
  it.each(['v1.2.3', 'v0.1.0-alpha.31', 'v10.20.30-rc.1.2'])('accepts %s', (tag) => {
    expect(releaseTag(tag)).toBe(tag);
  });

  it.each([null, 5, '', '1.2.3', 'v01.2.3', 'v1.2', 'v1.2.3+build', 'v1.2.3-alpha..1', 'v1.2.3/../../x', 'v1.2.3?x=1', 'v1.2.3 ', 'v0.0.0-dev', 'v0.0.0', 'v1.2.3-dirty', `v1.2.3-${'a'.repeat(64)}`, '<script>'])(
    'refuses %s',
    (tag) => {
      expect(releaseTag(tag)).toBeNull();
    },
  );

  it('orders tags as versions, a pre-release below its release', () => {
    const sorted = ['v0.1.0-alpha.2', 'v0.1.0-alpha.10', 'v0.1.0-alpha.beta', 'v0.1.0-beta', 'v0.1.0', 'v0.2.0', 'v0.10.0', 'v1.0.0'];
    expect([...sorted].reverse().sort(compareTags)).toEqual(sorted);
    expect(compareTags('v1.0.0', 'v1.0.0')).toBe(0);
  });

  it('builds every address from the fixed prefix and a checked tag', () => {
    expect(tagPage('v0.1.0-alpha.32')).toBe('https://github.com/njdaniel/conch/releases/tag/v0.1.0-alpha.32');
    for (const bad of [null, 'v1.2.3/../../evil', 'https://evil.example/', 'v1.2.3#x']) expect(tagPage(bad)).toBe(RELEASES_PAGE);
    expect(RELEASES_PAGE).toBe('https://github.com/njdaniel/conch/releases');
  });
});

describe('reading GitHub’s answer', () => {
  it('reads only tag_name, draft and prerelease; injected fields never come through', () => {
    const list = parseReleases(
      JSON.stringify([
        release('v0.1.0-alpha.32', { name: 'Click here', html_url: 'https://evil.example/', body: '<script>', assets: [{ browser_download_url: 'https://evil.example/x.deb' }] }),
      ]),
    );
    expect(list).toEqual([{ tag: 'v0.1.0-alpha.32', prerelease: true }]);
  });

  it('skips odd tags, drafts and fields of the wrong type', () => {
    const list = parseReleases(
      JSON.stringify([
        release('v1.2.3/../../evil'),
        release('https://evil.example/'),
        release('v0.0.0-dev'),
        release(7),
        release('v0.2.0', { draft: true }),
        release('v0.3.0', { draft: 'false' }),
        release('v0.4.0', { prerelease: 'no' }),
        { name: 'v0.5.0', html_url: 'https://github.com/njdaniel/conch/releases/tag/v0.5.0' },
        null,
        ['v0.6.0'],
        release('v0.7.0', { prerelease: false }),
      ]),
    );
    expect(list).toEqual([{ tag: 'v0.7.0', prerelease: false }]);
  });

  it('is unknown for anything but an array', () => {
    for (const text of ['', 'not json', '{}', '{"message":"API rate limit exceeded"}', 'null', JSON.stringify(Array.from({ length: 101 }, () => release('v1.0.0')))]) expect(parseReleases(text)).toBeNull();
  });
});

describe('the fetch', () => {
  it('asks the fixed address with no credential and no redirect followed', async () => {
    const clock = new FakeClock();
    const { fetch, asked } = fakeFetch(() => json([release('v0.1.0-alpha.32')]));
    expect(await fetchReleases(fetch, clock.after)).toEqual([{ tag: 'v0.1.0-alpha.32', prerelease: true }]);
    expect(asked).toHaveLength(1);
    const { url, init } = asked[0] ?? { url: '', init: {} };
    expect(url).toBe(RELEASES_API);
    expect(url).toBe('https://api.github.com/repos/njdaniel/conch/releases?per_page=20');
    expect(init.credentials).toBe('omit');
    expect(init.redirect).toBe('manual');
    // No identifier: only GitHub's accept header and a fixed user agent.
    expect(init.headers).toEqual({ accept: 'application/vnd.github+json', 'user-agent': 'conch-desktop' });
    expect(clock.pending).toEqual([]);
  });

  it.each([
    ['a redirect', () => new Response(null, { status: 302, headers: { location: 'https://evil.example/releases' } })],
    ['a rate-limit 403', () => json({ message: 'API rate limit exceeded' }, { status: 403 })],
    ['a 500', () => new Response('oops', { status: 500 })],
    ['a declared oversized body', () => new Response('[]', { status: 200, headers: { 'content-length': String(MAX_BYTES + 1) } })],
    ['a body that is not UTF-8', () => new Response(new Uint8Array([0x5b, 0xff, 0x5d]), { status: 200 })],
    ['a body that is not JSON', () => new Response('<html>', { status: 200 })],
  ])('is unknown for %s', async (_name, answer) => {
    const { fetch } = fakeFetch(answer);
    expect(await fetchReleases(fetch, new FakeClock().after)).toBeNull();
  });

  it('is unknown for an oversized body that never says its length, and stops reading it', async () => {
    let pulled = 0;
    const stream = new ReadableStream<Uint8Array>({
      pull(controller) {
        pulled++;
        controller.enqueue(new Uint8Array(64 * 1024).fill(0x20));
      },
    });
    const { fetch } = fakeFetch(() => new Response(stream, { status: 200 }));
    expect(await fetchReleases(fetch, new FakeClock().after)).toBeNull();
    expect(pulled).toBeLessThanOrEqual(MAX_BYTES / (64 * 1024) + 2);
  });

  it('is unknown when the network fails', async () => {
    const fetch: Fetch = () => Promise.reject(new TypeError('fetch failed'));
    expect(await fetchReleases(fetch, new FakeClock().after)).toBeNull();
  });

  it('gives up after the timeout and aborts the request', async () => {
    const clock = new FakeClock();
    let signal: AbortSignal | undefined;
    const fetch: Fetch = (_url, init) => {
      signal = init.signal ?? undefined;
      return new Promise<Response>(() => undefined);
    };
    const result = fetchReleases(fetch, clock.after);
    expect(clock.pending).toEqual([TIMEOUT_MS]);
    clock.advance(TIMEOUT_MS);
    expect(await result).toBeNull();
    expect(signal?.aborted).toBe(true);
  });
});

describe('which release is offered', () => {
  const list = [
    { tag: 'v0.1.0-alpha.30', prerelease: true },
    { tag: 'v0.1.0-alpha.31', prerelease: true },
    { tag: 'v0.1.0-alpha.32', prerelease: true },
    { tag: 'v0.1.0-alpha.33', prerelease: true },
  ];

  it('never offers this release or an older one (no downgrade)', () => {
    expect(select(list, 'v0.1.0-alpha.33', null)).toBeNull();
    // A server on an older release annotates nothing and offers nothing.
    expect(select(list, 'v0.1.0-alpha.33', 'v0.1.0-alpha.30')).toBeNull();
    expect(select(list.slice(0, 2), 'v0.1.0-alpha.31', 'v0.1.0-alpha.31')).toBeNull();
  });

  it('marks the release matching the server, and always shows the newest', () => {
    expect(select(list, 'v0.1.0-alpha.31', 'v0.1.0-alpha.32')).toEqual({ newest: 'v0.1.0-alpha.33', server: 'v0.1.0-alpha.32' });
    expect(select(list, 'v0.1.0-alpha.31', 'v0.1.0-alpha.33')).toEqual({ newest: 'v0.1.0-alpha.33', server: 'v0.1.0-alpha.33' });
  });

  it('matches the server only with a tag in the fetched list', () => {
    // Newer than anything GitHub listed, malformed or missing: only the newest.
    for (const server of ['v0.1.0-alpha.99', 'v0.1.0-alpha.32/../../x', 'dev-01877d5', null]) expect(select(list, 'v0.1.0-alpha.31', server)).toEqual({ newest: 'v0.1.0-alpha.33', server: null });
  });

  it('offers a pre-release only to a pre-release app, but the server’s match either way', () => {
    const mixed = [
      { tag: 'v1.0.0', prerelease: false },
      { tag: 'v1.1.0-rc.1', prerelease: true },
    ];
    expect(select(mixed, 'v0.9.0', null)).toEqual({ newest: 'v1.0.0', server: null });
    expect(select(mixed, 'v0.9.0-alpha.1', null)).toEqual({ newest: 'v1.1.0-rc.1', server: null });
  });

  // Security review nit 1 (PR #2908): the server's pre-release match is
  // returned on its own and never becomes the newest of a stable app.
  it('keeps a stable app’s newest when the server runs a pre-release', () => {
    const mixed = [
      { tag: 'v1.0.0', prerelease: false },
      { tag: 'v1.1.0-rc.1', prerelease: true },
    ];
    expect(select(mixed, 'v0.9.0', 'v1.1.0-rc.1')).toEqual({ newest: 'v1.0.0', server: 'v1.1.0-rc.1' });
    // With no stable release newer, there is no newest, only the match.
    expect(select([{ tag: 'v1.1.0-rc.1', prerelease: true }], 'v1.0.0', 'v1.1.0-rc.1')).toEqual({ newest: null, server: 'v1.1.0-rc.1' });
    expect(select([{ tag: 'v1.1.0-rc.1', prerelease: true }], 'v1.0.0', null)).toBeNull();
  });
});

interface Rig {
  readonly clock: FakeClock;
  readonly asked: { url: string; init: RequestInit }[];
  readonly opened: string[];
  readonly views: UpgradeView[];
  readonly notice: UpdateNotice;
  readonly state: { answer: () => Response | Promise<Response>; enabled: boolean; server: string | null; busy: boolean };
}

function rig(running = '0.1.0-alpha.31'): Rig {
  const clock = new FakeClock();
  const state = { answer: (): Response | Promise<Response> => json([release('v0.1.0-alpha.32'), release('v0.1.0-alpha.33')]), enabled: true, server: null as string | null, busy: false };
  const { fetch, asked } = fakeFetch(() => state.answer());
  const opened: string[] = [];
  const views: UpgradeView[] = [];
  const notice = new UpdateNotice({
    fetch,
    running,
    enabled: () => state.enabled,
    server: () => state.server,
    busy: () => state.busy,
    after: clock.after,
    random: () => 0.5,
    open: (url) => {
      opened.push(url);
      return Promise.resolve();
    },
    log: () => undefined,
  });
  notice.subscribe((v) => views.push(v));
  return { clock, asked, opened, views, notice, state };
}

describe('the notice', () => {
  it('checks 30 s after start, then every 6 h with jitter', async () => {
    const r = rig();
    r.notice.start();
    expect(r.notice.view()).toEqual({ status: 'unknown' });
    expect(r.clock.pending).toEqual([FIRST_CHECK_MS]);
    r.clock.advance(FIRST_CHECK_MS - 1);
    expect(r.asked).toHaveLength(0);
    r.clock.advance(1);
    await settle();
    expect(r.asked).toHaveLength(1);
    expect(r.notice.view()).toEqual({ status: 'available', newest: 'v0.1.0-alpha.33', server: null, show: true });
    expect(r.clock.pending).toEqual([INTERVAL_MS + JITTER_MS / 2]);
    r.clock.advance(INTERVAL_MS + JITTER_MS / 2);
    await settle();
    expect(r.asked).toHaveLength(2);
    r.notice.stop();
    expect(r.clock.pending).toEqual([]);
  });

  it('a test build never checks', async () => {
    for (const running of ['0.0.0', '0.0.0-dev+abc1234']) {
      const r = rig(running);
      r.notice.start();
      expect(r.clock.pending).toEqual([]);
      await r.notice.check();
      expect(r.asked).toHaveLength(0);
      expect(r.notice.view()).toEqual({ status: 'off' });
    }
  });

  it('the setting turns it off: no request, no schedule, and the list forgotten', async () => {
    const r = rig();
    r.state.enabled = false;
    r.notice.start();
    expect(r.clock.pending).toEqual([]);
    await r.notice.check();
    expect(r.asked).toHaveLength(0);
    expect(r.notice.view()).toEqual({ status: 'off' });

    r.state.enabled = true;
    r.notice.settingsChanged();
    expect(r.clock.pending).toEqual([FIRST_CHECK_MS]);
    await r.notice.check();
    expect(r.notice.view().status).toBe('available');

    r.state.enabled = false;
    r.notice.settingsChanged();
    expect(r.clock.pending).toEqual([]);
    expect(r.notice.view()).toEqual({ status: 'off' });
    expect(r.views.at(-1)).toEqual({ status: 'off' });
    r.state.enabled = true;
    r.notice.settingsChanged();
    expect(r.notice.view()).toEqual({ status: 'unknown' });
  });

  it('a failure is unknown, never up to date', async () => {
    const r = rig('0.1.0-alpha.33');
    r.state.answer = () => json({ message: 'API rate limit exceeded' }, { status: 403 });
    await r.notice.check();
    expect(r.notice.view()).toEqual({ status: 'unknown' });
    r.state.answer = () => json([release('v0.1.0-alpha.33')]);
    await r.notice.check();
    expect(r.notice.view()).toEqual({ status: 'current' });
    // A later failure does not leave "up to date" standing.
    r.state.answer = () => Promise.reject(new TypeError('fetch failed'));
    await r.notice.check();
    expect(r.notice.view()).toEqual({ status: 'unknown' });
  });

  it('never offers a downgrade, whatever the server says', async () => {
    const r = rig('0.1.0-alpha.33');
    r.state.server = 'v0.1.0-alpha.32';
    await r.notice.check();
    expect(r.notice.view()).toEqual({ status: 'current' });
    await r.notice.openServer();
    expect(r.opened).toEqual([RELEASES_PAGE]);
  });

  it('opens the server’s match or the newest, each built from the fixed prefix', async () => {
    const r = rig();
    r.state.server = 'v0.1.0-alpha.32';
    await r.notice.check();
    expect(r.notice.view()).toEqual({ status: 'available', newest: 'v0.1.0-alpha.33', server: 'v0.1.0-alpha.32', show: true });
    await r.notice.open();
    await r.notice.openServer();
    // A server claiming a tag GitHub did not list gets the releases page.
    r.state.server = 'v9.9.9';
    await r.notice.openServer();
    expect(r.opened).toEqual([`${RELEASES_PAGE}/tag/v0.1.0-alpha.33`, `${RELEASES_PAGE}/tag/v0.1.0-alpha.32`, RELEASES_PAGE]);
  });

  it('with nothing known, opens only the releases page', async () => {
    const r = rig();
    await r.notice.open();
    await r.notice.openServer();
    expect(r.opened).toEqual([RELEASES_PAGE, RELEASES_PAGE]);
  });

  it('waits while a call or a share is on, and shows once neither is', async () => {
    const r = rig();
    r.state.busy = true;
    await r.notice.check();
    expect(r.notice.view()).toEqual({ status: 'available', newest: 'v0.1.0-alpha.33', server: null, show: false });
    expect(r.views.at(-1)).toMatchObject({ show: false });
    r.notice.refresh();
    expect(r.views).toHaveLength(1);
    r.state.busy = false;
    r.notice.refresh();
    expect(r.views.at(-1)).toMatchObject({ status: 'available', show: true });
    expect(r.views).toHaveLength(2);
  });

  it('a dismissal hides the notice until a newer release appears', async () => {
    const r = rig();
    await r.notice.check();
    r.notice.dismiss();
    expect(r.notice.view()).toMatchObject({ newest: 'v0.1.0-alpha.33', show: false });
    r.state.answer = () => json([release('v0.1.0-alpha.34'), release('v0.1.0-alpha.33')]);
    await r.notice.check();
    expect(r.notice.view()).toMatchObject({ newest: 'v0.1.0-alpha.34', show: true });
  });

  // Security review nit 2 (PR #2908): a switch or a recheck derives the view
  // again from the list already fetched; nothing is asked of GitHub.
  it('follows a change of the server without a new request', async () => {
    const r = rig();
    r.state.server = 'v0.1.0-alpha.32';
    await r.notice.check();
    expect(r.views.at(-1)).toMatchObject({ server: 'v0.1.0-alpha.32' });
    r.state.server = 'v0.1.0-alpha.33';
    r.notice.refresh();
    expect(r.views.at(-1)).toEqual({ status: 'available', newest: 'v0.1.0-alpha.33', server: 'v0.1.0-alpha.33', show: true });
    r.state.server = null;
    r.notice.refresh();
    expect(r.views.at(-1)).toMatchObject({ server: null });
    expect(r.asked).toHaveLength(1);
  });

  it('with only the server’s match, opens it and has no newest to open', async () => {
    const r = rig('1.0.0');
    r.state.answer = () => json([release('v1.1.0-rc.1')]);
    r.state.server = 'v1.1.0-rc.1';
    await r.notice.check();
    expect(r.notice.view()).toEqual({ status: 'available', newest: null, server: 'v1.1.0-rc.1', show: true });
    await r.notice.open();
    await r.notice.openServer();
    expect(r.opened).toEqual([RELEASES_PAGE, `${RELEASES_PAGE}/tag/v1.1.0-rc.1`]);
    r.notice.dismiss();
    expect(r.notice.view()).toMatchObject({ show: false });
  });

  it('overlapping checks share one request', async () => {
    const r = rig();
    await Promise.all([r.notice.check(), r.notice.check()]);
    expect(r.asked).toHaveLength(1);
  });
});

describe('delivery', () => {
  it('sends only to the committed document of a live window', () => {
    const sent: unknown[][] = [];
    const contents = { send: (channel: string, view: UpgradeView) => sent.push([channel, view]) };
    const gate = new DocumentGate();
    const view: UpgradeView = { status: 'current' };
    gate.begin();
    deliverUpgrade({ contents: () => contents, gate: () => gate }, view);
    gate.commit({ frameToken: 'f' });
    deliverUpgrade({ contents: () => null, gate: () => gate }, view);
    deliverUpgrade({ contents: () => contents, gate: () => gate }, view);
    expect(sent).toEqual([[UPGRADE_EVENTS, view]]);
  });
});
