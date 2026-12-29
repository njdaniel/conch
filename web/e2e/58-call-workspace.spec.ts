// The persistent call workspace (issue #1498): text navigation changes no
// voice state, compact is a docked in-memory layout, and cameras, speakers,
// share ends and voice removal never change that layout by themselves. The
// same machine supplies fake microphone, camera and screen devices through
// the pinned LiveKit of voice-world.ts; these are not real-device tests.
import type { Browser, BrowserContextOptions, ConsoleMessage, Locator, Page, Request, Route } from '@playwright/test';
import { secretLines, withoutJoinTokenInSocketRefusals, type BrowserLogEntry } from './console-lines';
import { channelButton, drawDesktopStrip, expect, openChannel, showView, test } from './fixtures';
import { enter, inbound as inboundStats, joinVoice, leave, type Someone } from './people';
import { dockerAvailable, startVoiceWorld, type Member, type VoiceWorld } from './voice-world';
import { voicePresenceV2Schema, type VoicePresenceV2 } from '../src/schema/voice';

// A person is people.ts's Someone: its pages keep every peer connection (for
// inbound and kept) and are watched.
type Person = Someone;

const voice = (page: Page) => page.getByRole('region', { name: 'Voice', exact: true });
const call = (page: Page) => page.getByRole('region', { name: 'Video call' });
const shareView = (page: Page) => page.getByRole('region', { name: 'Shared screen' });
const liveBadge = (scope: Page | Locator) => scope.getByRole('img', { name: 'sharing their screen', exact: true });
// Compact shows the badge alone. The unwatched card keeps its publisher's name.
const tile = (page: Page, name: string): Locator => page.locator('.call-share')
  .getByRole('region', { name: `${name}'s stream`, exact: true }).filter({ has: liveBadge(page) });

// inbound is the page's total decoded video frames from every open connection.
const inbound = async (page: Page): Promise<number> => (await inboundStats(page)).frames;

// kept is whether the originally watched element is still the one on screen,
// and how many peer connections this page has made.
async function kept(page: Page): Promise<{ readonly same: boolean; readonly connections: number }> {
  return page.evaluate(() => {
    const w = window as unknown as { __pcs: RTCPeerConnection[]; __kept?: Element | null };
    const video = document.querySelector('[aria-label="Shared screen"] video');
    w.__kept ??= video;
    return { same: video !== null && w.__kept === video, connections: w.__pcs.length };
  });
}

// keptCamera is the same identity check for a received camera across layout
// toggles. Camera off/on deliberately replaces it, so check only across toggles.
async function keptCamera(page: Page): Promise<boolean> {
  return page.evaluate(() => {
    const w = window as unknown as { __keptCamera?: Element | null };
    const video = document.querySelector('[aria-label="carol\'s camera"]');
    w.__keptCamera ??= video;
    return video !== null && w.__keptCamera === video;
  });
}

// voiceSnapshot reads what the strip exposes of VoiceState: phase and channel,
// mute, deafen, push-to-talk, camera and share, not the viewed text channel.
async function voiceSnapshot(page: Page) {
  const strip = voice(page);
  return {
    phase: await strip.locator('.voice-phase').textContent(),
    transmit: await strip.locator('.voice-bar .voice-tx').textContent(),
    muted: await strip.getByRole('button', { name: 'Mute', exact: true }).getAttribute('aria-pressed'),
    deafened: await strip.getByRole('button', { name: 'Deafen', exact: true }).getAttribute('aria-pressed'),
    pushToTalk: await strip.getByRole('button', { name: 'Open mic', exact: true }).getAttribute('aria-pressed'),
    camera: await strip.getByRole('button', { name: 'Camera', exact: true }).getAttribute('aria-pressed'),
    share: await strip.getByRole('button', { name: 'Share screen', exact: true }).textContent(),
  };
}

// expectComposerShown checks the composer as the page is, without scrolling:
// its field and Send are wholly on screen and nothing covers either centre.
async function expectComposerShown(page: Page): Promise<void> {
  const size = page.viewportSize();
  if (size === null) throw new Error('no viewport');
  for (const element of [page.getByLabel('Message #voice-room'), page.getByRole('button', { name: 'Send' })]) {
    const box = await element.boundingBox();
    if (box === null) throw new Error('the composer has no box');
    expect(box.y).toBeGreaterThanOrEqual(0);
    expect(box.y + box.height).toBeLessThanOrEqual(size.height);
    const reached = await element.evaluate((el) => {
      const r = el.getBoundingClientRect();
      const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
      return at !== null && (at === el || el.contains(at));
    });
    expect(reached, 'nothing covers the composer').toBe(true);
  }
}

// openWorkspaceChannel also opens the archived group, whose rows are collapsed
// until asked for; the ordinary openChannel helper expects a visible row.
async function openWorkspaceChannel(page: Page, name: string): Promise<void> {
  if (name === 'workspace-archived' && !(await channelButton(page, name).isVisible())) {
    await showView(page, 'Channels');
    await page.getByRole('button', { name: /^Archived \(\d+\)$/ }).click();
  }
  await openChannel(page, name);
}

const conflictMessage = 'Failed to load resource: the server responded with a status of 409 (Conflict)';

// A claim-scoped release can lose the race with room rotation (#2829).
// While watching, the page's fetch records each DELETE it issues to the
// retired claim's URL, and whether the Stop sharing click had happened when
// the page issued it. One line is excused, and only when exactly one such
// DELETE was issued, after the click, and conchd answered it 409
// voice_share_stale, and Chromium logged exactly one 409 for that URL.
async function watchRetiredShareRelease(
  stopSharing: Locator, releaseUrl: string, lines: readonly string[],
): Promise<() => Promise<number | undefined>> {
  const page = stopSharing.page();
  const watch = await stopSharing.evaluateHandle((button, url) => {
    const state = { clicked: false, releases: [] as { afterClick: boolean; status?: number; code?: unknown }[] };
    const own = Object.getOwnPropertyDescriptor(window, 'fetch');
    const original = window.fetch.bind(window);
    const onClick = (event: Event) => {
      if (event.target instanceof Node && button.contains(event.target)) state.clicked = true;
    };
    const watched: typeof window.fetch = async (input, init) => {
      const method = init?.method ?? (input instanceof Request ? input.method : 'GET');
      const target = new URL(input instanceof Request ? input.url : input, location.href).href;
      const release = method.toUpperCase() === 'DELETE' && target === url
        ? { afterClick: state.clicked, status: undefined as number | undefined, code: undefined as unknown }
        : undefined;
      if (release !== undefined) state.releases.push(release);
      const response = await original(input, init);
      if (release !== undefined) {
        release.status = response.status;
        const body: unknown = await response.clone().json().catch(() => null);
        if (body !== null && typeof body === 'object' && 'code' in body) release.code = body.code;
      }
      return response;
    };
    window.addEventListener('click', onClick, { capture: true });
    window.fetch = watched;
    return {
      state,
      stop: () => {
        window.removeEventListener('click', onClick, { capture: true });
        if (window.fetch === watched && own !== undefined) Object.defineProperty(window, 'fetch', own);
      },
    };
  }, releaseUrl);
  const errors: number[] = [];
  const onConsole = (message: ConsoleMessage) => {
    // Chromium's own network line has no arguments; a script's console.error
    // of the same text has one.
    if (message.type() === 'error' && message.text() === conflictMessage &&
        message.location().url === releaseUrl && message.args().length === 0) {
      // The page watcher was attached first and already appended this line.
      errors.push(lines.length - 1);
    }
  };
  page.on('console', onConsole);
  return async () => {
    page.off('console', onConsole);
    const releases = await watch.evaluate(({ state, stop }) => {
      stop();
      return state.releases;
    });
    await watch.dispose();
    const [release] = releases;
    if (releases.length !== 1 || errors.length !== 1 || release === undefined) return;
    if (release.afterClick && release.status === 409 && release.code === 'voice_share_stale') return errors[0];
  };
}

test('only the browser conflict for the retired share release is allowed', async ({ page }) => {
  const origin = 'http://call-workspace.test';
  const path = '/v1/channels/voice-room/voice/share';
  const retired = `${origin}${path}?started_at=2026-12-15T01%3A00%3A00Z`;
  const current = `${origin}${path}?started_at=2026-12-15T01%3A00%3A01Z`;
  const lines: string[] = [];
  page.on('console', (message) => { lines.push(`${message.type()}: ${message.text()}`); });
  await page.route(origin + '/', (route) => route.fulfill({
    contentType: 'text/html', body: '<!doctype html><button>Stop sharing</button>',
  }));
  await page.goto(origin);
  const stopSharing = page.getByRole('button', { name: 'Stop sharing' });
  const requestRelease = (method: string, url: string) => page.evaluate(async ({ url, method }) => {
    const response = await fetch(url, { method });
    await response.json();
  }, { url, method });

  async function check(method: string, url: string, code: string, allowed: boolean, count = 1): Promise<void> {
    const respond = (route: Route) => route.fulfill({ status: 409, json: { code } });
    await page.route(url, respond);
    try {
      const finish = await watchRetiredShareRelease(stopSharing, retired, lines);
      // An app log with the same text must still fail expectClean.
      const scriptLog = page.waitForEvent('console', (message) =>
        message.location().url === retired && message.text() === conflictMessage && message.args().length === 1);
      await page.addScriptTag({ content: `console.error(${JSON.stringify(conflictMessage)});\n//# sourceURL=${retired}` });
      await scriptLog;
      await stopSharing.click();
      const before = lines.length;
      for (let i = 0; i < count; i++) {
        const logged = page.waitForEvent('console', (message) => message.location().url === url && message.text() === conflictMessage);
        await requestRelease(method, url);
        await logged;
      }
      expect(await finish()).toBe(allowed ? before : undefined);
    } finally {
      await page.unroute(url, respond);
    }
  }

  await check('DELETE', retired, 'voice_share_stale', true);
  await check('POST', retired, 'voice_share_stale', false);
  await check('DELETE', current, 'voice_share_stale', false);
  await check('DELETE', retired, 'voice_no_session', false);
  await check('DELETE', retired, 'voice_share_stale', false, 2);

  const finish = await watchRetiredShareRelease(stopSharing, retired, lines);
  // The page issues the DELETE before the click; its 409 is held until after
  // the click, so only when the page issued it tells the two apart.
  await page.route(retired, async (route) => {
    await stopSharing.click();
    await route.fulfill({ status: 409, json: { code: 'voice_share_stale' } });
  }, { times: 1 });
  const logged = page.waitForEvent('console', (message) => message.location().url === retired && message.text() === conflictMessage);
  await requestRelease('DELETE', retired);
  await logged;
  expect(await finish(), 'a release issued before the click stays unexpected').toBeUndefined();
  expect(await page.evaluate(() => window.fetch.toString()), 'the page has its own fetch back').toContain('[native code]');
});

test.describe('the persistent call workspace', () => {
  let vw: VoiceWorld;
  let stopWorld: (() => void) | undefined;

  test.beforeAll(async ({ }, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('the call workspace suite needs Docker for the pinned LiveKit image');
      info.skip(true, 'Docker is not available; the call workspace suite needs it');
      return;
    }
    const { loadWorld } = await import('./world');
    vw = await startVoiceWorld(loadWorld());
    stopWorld = vw.stop;
    // Carol's camera scenario needs the member grant, as spec 45 sets it.
    const read = await vw.api(vw.operator, 'GET', '/v1/permissions');
    expect(read.status).toBe(200);
    const { revision } = JSON.parse(read.text) as { revision: number };
    const put = await vw.api(vw.operator, 'PUT', '/v1/permissions', {
      revision,
      changes: [
        { permission: 'use_camera', role: 'operator', granted: true },
        { permission: 'use_camera', role: 'member', granted: true },
      ],
    });
    expect(put.status, put.text).toBe(200);
    for (const [name, archived] of [['workspace-text', false], ['workspace-archived', true]] as const) {
      const made = await vw.api(vw.operator, 'POST', '/v0/channels', { name });
      expect(made.status, made.text).toBe(201);
      const id = (JSON.parse(made.text) as { channel: { id: number } }).channel.id;
      // Membership puts the channel directly in each person's navigation.
      for (const member of [vw.alice, vw.bob, vw.carol]) {
        const added = await vw.api(vw.operator, 'PUT', `/v1/channels/${name}/members/${String(member.id)}`);
        expect(added.status, added.text).toBe(204);
      }
      if (!archived) continue;
      const putArchived = await vw.api(vw.operator, 'PUT', `/v1/channels/${String(id)}/settings`, { archived: true });
      expect(putArchived.status, putArchived.text).toBe(200);
    }
  });

  test.afterAll(() => {
    stopWorld?.();
  });

  // The member cell of use_camera, restored after every revocation check.
  async function memberCamera(on: boolean): Promise<void> {
    const read = await vw.api(vw.operator, 'GET', '/v1/permissions');
    expect(read.status).toBe(200);
    const { revision } = JSON.parse(read.text) as { revision: number };
    const changes = on
      ? [
          { permission: 'use_camera', role: 'operator', granted: true },
          { permission: 'use_camera', role: 'member', granted: true },
        ]
      : [{ permission: 'use_camera', role: 'member', granted: false }];
    const put = await vw.api(vw.operator, 'PUT', '/v1/permissions', { revision, changes });
    expect(put.status, put.text).toBe(200);
  }

  const person = (browser: Browser, member: Member, options?: BrowserContextOptions, before?: (page: Page) => Promise<void>): Promise<Person> =>
    enter(browser, vw, member, { ...(options === undefined ? {} : { context: options }), ...(before === undefined ? {} : { before }) });

  const join = (p: Person): Promise<void> => joinVoice(p, 'Join voice');

  async function share(p: Person): Promise<void> {
    await voice(p.page).getByRole('button', { name: 'Share screen' }).click();
    await expect(voice(p.page)).toContainText('You are sharing your screen with sound.', { timeout: 30_000 });
  }

  async function watching(p: Person): Promise<void> {
    await tile(p.page, 'alice').getByRole('button', { name: 'Watch stream' }).click({ timeout: 30_000 });
    const player = shareView(p.page).filter({ has: p.page.getByLabel("alice's screen", { exact: true }) });
    await expect(liveBadge(player)).toHaveText('LIVE');
    await expect.poll(() => inbound(p.page), { timeout: 30_000 }).toBeGreaterThan(10);
    const before = await inbound(p.page);
    await expect.poll(() => inbound(p.page), { timeout: 15_000 }).toBeGreaterThan(before);
  }

  async function camera(p: Person, on: boolean): Promise<void> {
    const button = voice(p.page).getByRole('button', { name: 'Camera', exact: true });
    await expect(button).toHaveAttribute('aria-pressed', String(!on));
    await button.click();
    if (on) await expect(voice(p.page)).toContainText('Sending video', { timeout: 30_000 });
    else await expect(voice(p.page)).not.toContainText('Sending video', { timeout: 30_000 });
    await expect(button).toHaveAttribute('aria-pressed', String(on));
  }

  async function expectClean(p: Person, renewalLog: readonly BrowserLogEntry[] = [], retiredShareError?: number): Promise<void> {
    await p.watch.settled();
    const lines = withoutJoinTokenInSocketRefusals(p.watch.console, renewalLog, vw.livekitOrigin);
    expect(secretLines(lines, p.watch.browserLog, vw.secrets), 'a secret in the console').toEqual([]);
    // Skip only a line whose token the shared matcher removed or the confirmed
    // release of a retired share. Both still went through the secret check.
    const errors = lines.filter((line, i) => i !== retiredShareError && line === p.watch.console[i] && /^(error|pageerror): /.test(line));
    expect(errors, `${p.member.name} has no unexpected console error`).toEqual([]);
    expect(p.watch.console.filter((line) => /Content Security Policy|Refused to|[Pp]ermissions policy/.test(line))).toEqual([]);
    expect(p.watch.policy, 'Permissions-Policy reports').toEqual([]);
    expect(p.watch.failed, 'requests to conchd that failed').toEqual([]);
  }

  // The share's own <audio> refuses to play until window.__blockShareSound is
  // cleared, as a phone's autoplay rule does: ShareView then offers "Tap to
  // play sound".
  const blockShareSound = async (page: Page): Promise<void> => {
    await page.addInitScript(() => {
      const w = window as unknown as { __blockShareSound?: boolean };
      w.__blockShareSound = true;
      // The original method is called back with the element it was called on.
      // eslint-disable-next-line @typescript-eslint/unbound-method
      const play = HTMLMediaElement.prototype.play;
      HTMLMediaElement.prototype.play = function (this: HTMLMediaElement) {
        if (w.__blockShareSound === true && this instanceof HTMLAudioElement && (this.getAttribute('aria-label') ?? '').endsWith('stream audio')) {
          return Promise.reject(new DOMException('blocked for the test', 'NotAllowedError'));
        }
        return play.call(this);
      };
    });
  };
  // A pointer over the share shows its controls (they fade after a pause). Two
  // moves a pixel apart, so that one is a move wherever the pointer was.
  const wake = async (page: Page): Promise<void> => {
    const box = await shareView(page).locator('.share-frame').boundingBox();
    if (box === null) throw new Error('no share frame');
    await page.mouse.move(box.x + box.width / 2 + 1, box.y + box.height / 3);
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 3);
  };
  const controlsOpacity = (page: Page): Promise<string> => shareView(page).locator('.share-controls').evaluate((el) => getComputedStyle(el).opacity);
  // Wakes and acts, again until act succeeds. One move is not enough (issue
  // #3592): a slow machine can let the controls fade again before act gets to
  // them, and after a resize the members drawer may still lie over the picture
  // when the move lands, so that the share never sees it.
  const whileShown = (page: Page, act: () => Promise<void>) => expect(async () => {
    await wake(page);
    await act();
  }).toPass({ timeout: 20_000 });
  // The row fades in over a moment (app.css): wait that out before another move.
  const shown = (page: Page, message?: string) => expect.poll(() => controlsOpacity(page), { timeout: 2000, ...(message === undefined ? {} : { message }) }).toBe('1');
  const wakeShown = (page: Page) => whileShown(page, () => shown(page));
  // For a tap or a press, which cannot be made again without changing what is
  // checked: watched in the page from before it, so what it did is not missed.
  // shown: the row has come back since. onlyWoke: the press came while the row
  // was faded or waking, which makes it only a wake.
  type Row = { shown: boolean; onlyWoke: boolean };
  const watchRow = (page: Page) => shareView(page).evaluate((share) => {
    const row: Row = { shown: false, onlyWoke: false };
    (window as unknown as { __row?: Row }).__row = row;
    share.addEventListener('pointerdown', () => { row.onlyWoke = share.classList.contains('idle') || share.classList.contains('waking'); }, { capture: true, once: true });
    new MutationObserver(() => { if (!share.classList.contains('idle')) row.shown = true; }).observe(share, { attributeFilter: ['class'] });
  });
  const watchedRow = (page: Page) => page.evaluate(() => (window as unknown as { __row?: Row }).__row);
  const broughtBack = (page: Page, message: string) => expect.poll(async () => (await watchedRow(page))?.shown, { message }).toBe(true);

  // Read the layout, not pixels. The stage keeps the size it always had. In
  // the open call view the share's controls are icon buttons on the picture's
  // bottom edge, like a video player's, so the frame takes what the view
  // leaves under the header (6rem at the least) and the video is contained in
  // it. In the closed phone Chat stage the controls stay in a row below.
  // Stop watching stays in the header in both layouts (#2694).
  const checkShare = async (page: Page, where: string, opts: { log?: boolean; open?: boolean } = {}) => {
    const open = opts.open ?? true;
    const share = shareView(page);
    const stop = share.getByRole('button', { name: 'Stop watching', exact: true });
    await expect(stop).toHaveText('Stop watching');
    await expect(stop.locator('svg')).toHaveCount(0);
    await expect(share.locator('.share-controls').getByRole('button', { name: 'Full screen' })).toBeVisible();
    const g = await share.evaluate((share) => {
      const stage = share.closest('.stage');
      const frame = share.querySelector('.share-frame');
      const video = frame?.querySelector('video');
      const controls = share.querySelector('.share-controls');
      const header = share.querySelector('.share-head');
      const stop = header?.querySelector('button');
      if (stage === null || frame === null || video == null || controls === null || header === null || stop == null) throw new Error('no share layout boxes');
      const view = share.closest('.call-view') ?? stage;
      const rect = (element: Element) => element.getBoundingClientRect().toJSON() as DOMRectInit;
      const within = (element: Element, outer: Element) => {
        const box = element.getBoundingClientRect();
        const bounds = outer.getBoundingClientRect();
        return box.width > 0 && box.height > 0 && box.left >= bounds.left - 1 && box.right <= bounds.right + 1 &&
          box.top >= bounds.top - 1 && box.bottom <= bounds.bottom + 1;
      };
      const style = getComputedStyle(view);
      const content = view.getBoundingClientRect().bottom - parseFloat(style.paddingBottom) - parseFloat(style.borderBottomWidth);
      const box = controls.getBoundingClientRect();
      const action = stop.getBoundingClientRect();
      const hit = document.elementFromPoint(action.left + action.width / 2, action.top + action.height / 2);
      // One line: every drawn control starts at the same height.
      const tops = [...controls.querySelectorAll('button, input')].map((e) => e.getBoundingClientRect()).filter((r) => r.width > 0).map((r) => Math.round(r.top));
      return {
        stage: rect(stage), view: rect(view), frame: rect(frame), video: rect(video), controls: rect(controls),
        floor: 6 * parseFloat(getComputedStyle(document.documentElement).fontSize),
        fit: getComputedStyle(video).objectFit,
        scrolls: view.scrollHeight > view.clientHeight + 1,
        videoInStage: within(video, stage) && within(video, view),
        controlsInFrame: within(controls, frame),
        controlsInStage: within(controls, stage) && within(controls, view),
        controlsInWindow: box.left >= -1 && box.top >= -1 && box.right <= window.innerWidth + 1 && box.bottom <= window.innerHeight + 1,
        stopAbovePicture: within(stop, header) && within(stop, stage) && action.bottom <= frame.getBoundingClientRect().top,
        stopIsHitTarget: stop.contains(hit),
        oneLine: tops.length > 0 && Math.max(...tops) - Math.min(...tops) <= 2,
        visibleLabels: [...controls.querySelectorAll('.label')].filter((e) => e.getBoundingClientRect().width > 2).length,
        // Under the frame: what the view's content leaves unused.
        slack: content - frame.getBoundingClientRect().bottom,
        // What the view has under the share header (the call head is above it, so is
        // not taken off again).
        room: content - header.getBoundingClientRect().bottom,
        log: document.querySelector('[role="log"]')?.getBoundingClientRect().height ?? 0,
      };
    });
    const details = JSON.stringify(g);
    expect.soft(g.fit, where).toBe('contain');
    expect.soft(g.video, `${where}: the video fills its frame\n${details}`).toEqual(g.frame);
    expect.soft(g.frame.height, `${where}: the frame keeps its floor\n${details}`).toBeGreaterThanOrEqual(g.floor - 1);
    expect.soft(g.videoInStage, `${where}: the video is inside the stage\n${details}`).toBe(true);
    expect.soft(g.controlsInWindow, `${where}: the controls are inside the window\n${details}`).toBe(true);
    expect.soft(g.stopAbovePicture, `${where}: Stop watching fits in the header above the picture\n${details}`).toBe(true);
    expect.soft(g.stopIsHitTarget, `${where}: the button's centre is pressable\n${details}`).toBe(true);
    if (open) {
      expect.soft(g.scrolls, `${where}: the call view needs no scrolling\n${details}`).toBe(false);
      expect.soft(g.controlsInFrame, `${where}: the controls are inside the frame\n${details}`).toBe(true);
      expect.soft(g.oneLine, `${where}: the controls are one line\n${details}`).toBe(true);
      expect.soft(g.controls.height, `${where}: the controls cover at most 64 px\n${details}`).toBeLessThanOrEqual(64);
      expect.soft(g.visibleLabels, `${where}: the controls are icons, their names read out\n${details}`).toBe(0);
      // At its floor the frame may use the view's bottom padding (8 px);
      // above it, it takes exactly what the view leaves.
      const atFloor = (g.frame.height ?? 0) <= g.floor + 1;
      expect.soft(g.slack <= 3 && g.slack >= (atFloor ? -9 : -3), `${where}: the frame fills the stage below the header\n${details}`).toBe(true);
    } else {
      expect.soft(g.controlsInStage, `${where}: the controls are inside the stage\n${details}`).toBe(true);
    }
    if (opts.log === true) expect.soft(g.log, `${where}: the message log keeps its 6rem floor\n${details}`).toBeGreaterThanOrEqual(95);
    return g;
  };
  // Each control, the pop-out and the focus button take a real pointer: a
  // trial click checks the point it would press is its own, not covered.
  const clickable = async (page: Page) => {
    const view = shareView(page);
    for (const control of [
      view.getByRole('button', { name: /^(Mute|Unmute) share$/ }),
      view.getByRole('slider', { name: 'Share volume' }),
      view.getByRole('button', { name: 'Full screen' }),
      view.getByRole('button', { name: 'Stop watching' }),
      view.getByRole('button', { name: 'Pop out' }),
    ]) {
      await expect(control).toBeVisible();
      await whileShown(page, () => control.click({ trial: true, timeout: 5000 }));
    }
    await whileShown(page, () => view.getByRole('button', { name: /^Focus .*screen$/ }).click({ trial: true, position: { x: 8, y: 8 }, timeout: 5000 }));
  };

  test('P2187 P2694 a watched share fills its stage with Stop watching in its header', async ({ browser }) => {
    const people: Person[] = [];
    try {
      const a = await person(browser, vw.alice);
      people.push(a);
      const b = await person(browser, vw.bob, { viewport: { width: 1215, height: 900 } });
      people.push(b);
      const c = await person(browser, vw.carol, { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
      people.push(c);
      await drawDesktopStrip(b.page);
      await join(a);
      await join(b);
      await join(c);
      await share(a);

      await watching(b);
      const strip = await checkShare(b.page, '1215×900 under the desktop strip', { log: true });
      // The picture takes at least 85% of what the stage has under the header.
      expect.soft(strip.frame.height, `the picture under the strip, of ${String(strip.room)} px\n${JSON.stringify(strip)}`).toBeGreaterThanOrEqual(0.85 * strip.room);
      await clickable(b.page);
      await b.page.evaluate(() => { document.querySelector('.desktop-bar')?.remove(); });
      for (const [width, height] of [[1440, 900], [1920, 1080], [800, 700], [768, 700], [720, 700]] as const) {
        await b.page.setViewportSize({ width, height });
        await checkShare(b.page, `${String(width)}×${String(height)} browser`, { log: true });
        if (width < 1000) await clickable(b.page);
      }

      await watching(c);
      // The open view's picture has its focus button; the closed Chat stage's
      // has none (the empty box drawn over the video on main).
      await expect.soft(shareView(c.page).locator('.call-enlarge')).toHaveCount(1);
      for (const [width, height] of [[390, 844], [360, 740], [360, 640], [320, 640]] as const) {
        await c.page.setViewportSize({ width, height });
        const title = shareView(c.page).locator('.share-title');
        await expect(title.getByText(/Requested/)).toHaveCount(0);
        await expect(title.getByText('with sound', { exact: true })).toBeVisible();
        await checkShare(c.page, `${String(width)}×${String(height)} Voice`);
        await clickable(c.page);
      }
      await c.page.setViewportSize({ width: 390, height: 844 });
      await showView(c.page, 'Chat');
      await expect(c.page.locator('.call-stage')).toHaveCount(1);
      await checkShare(c.page, '390×844 Chat', { open: false });
      await expect.soft(shareView(c.page).locator('.call-enlarge')).toHaveCount(0);

      await showView(c.page, 'Voice');
      await call(c.page).getByRole('button', { name: 'Compact', exact: true }).click();
      await showView(c.page, 'Chat');
      await c.page.setViewportSize({ width: 320, height: 640 });
      const compact = c.page.locator('.call-stage.compact');
      const player = compact.getByRole('region', { name: 'Shared screen' });
      const playback = player.locator('.share-controls');
      await expect(compact.getByRole('button', { name: 'Expand', exact: true })).toBeVisible();
      for (const [name, row] of [['Stop watching', player.locator('header')], ['Mute share', playback], ['Pop out', playback]] as const) {
        const button = row.getByRole('button', { name, exact: true });
        await expect(button).toBeVisible();
        const target = await button.evaluate((el) => {
          const box = el.getBoundingClientRect();
          const row = el.closest('.share-controls, .share-head');
          if (row === null) throw new Error('no compact control row');
          const bounds = row.getBoundingClientRect();
          return {
            width: box.width,
            height: box.height,
            whole: box.left >= bounds.left && box.right <= Math.min(bounds.right, window.innerWidth),
            hit: el.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2)),
          };
        });
        expect.soft(target.width, `${name}: 320×640 compact Chat target width`).toBeGreaterThanOrEqual(44);
        expect.soft(target.height, `${name}: 320×640 compact Chat target height`).toBeGreaterThanOrEqual(44);
        expect.soft(target.whole, `${name}: 320×640 compact Chat target fits without scrolling`).toBe(true);
        expect.soft(target.hit, `${name}: 320×640 compact Chat target receives a tap`).toBe(true);
      }
    } finally {
      for (const p of people) await leave(p);
    }
  });

  test('P2187 the controls fade after a pause and return on a move, a tap or focus', async ({ browser }) => {
    test.setTimeout(120_000);
    const people: Person[] = [];
    try {
      const a = await person(browser, vw.alice);
      people.push(a);
      const b = await person(browser, vw.bob, { viewport: { width: 1440, height: 900 } });
      people.push(b);
      const c = await person(browser, vw.carol, { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
      people.push(c);
      await join(a);
      await join(b);
      await join(c);
      await share(a);
      await watching(b);
      await watching(c);

      // Desktop: shown at first, hidden after about 3 s (opacity 0, still in
      // the tab order), back on a pointer move.
      await wakeShown(b.page);
      await expect.poll(() => controlsOpacity(b.page), { timeout: 10_000 }).toBe('0');
      await expect(shareView(b.page).getByRole('button', { name: 'Full screen' })).toHaveCount(1);
      await wakeShown(b.page);
      // Tab into them: the row is shown and stays while focus is in it.
      await expect.poll(() => controlsOpacity(b.page), { timeout: 10_000 }).toBe('0');
      await b.page.mouse.move(2, 2);
      await shareView(b.page).getByRole('button', { name: /^Focus .*screen$/ }).focus();
      for (let i = 0; i < 6; i++) {
        await b.page.keyboard.press('Tab');
        if (await shareView(b.page).locator('.share-controls :focus').count() > 0) break;
      }
      await expect(shareView(b.page).locator('.share-controls :focus')).toHaveCount(1);
      await expect.poll(() => controlsOpacity(b.page)).toBe('1');
      await b.page.waitForTimeout(4500);
      expect(await controlsOpacity(b.page), 'still shown after 4.5 s with focus inside').toBe('1');
      await b.page.keyboard.press('Shift+Tab');
      await b.page.keyboard.press('Shift+Tab');
      await b.page.keyboard.press('Shift+Tab');
      await expect.poll(() => controlsOpacity(b.page), { timeout: 10_000 }).toBe('0');

      // Phone: a tap on the picture shows them.
      await expect.poll(() => controlsOpacity(c.page), { timeout: 10_000 }).toBe('0');
      const frame = await shareView(c.page).locator('.share-frame').boundingBox();
      if (frame === null) throw new Error('no share frame');
      // Each try starts from a faded row, so a retry asks the same of the tap
      // again: a stall can let the row fade before it is read.
      await expect(async () => {
        await expect.poll(() => controlsOpacity(c.page), { timeout: 10_000 }).toBe('0');
        await c.page.touchscreen.tap(frame.x + frame.width / 2, frame.y + frame.height / 4);
        await expect.poll(() => controlsOpacity(c.page), { timeout: 2000 }).toBe('1');
      }).toPass({ timeout: 30_000 });
    } finally {
      for (const p of people) await leave(p);
    }
  });

  // The hit target at the centre of each control: the control (or something in
  // it), not the picture's focus button over the whole frame.
  // The row's opacity is read in the same turn, so that the targets are known
  // to be the shown or the faded row's.
  const hitTargets = (page: Page) => shareView(page).evaluate((share) => {
    const controls = share.querySelector('.share-controls');
    if (controls === null) throw new Error('no controls');
    const out: { name: string; own: boolean; enlarge: boolean; row: boolean }[] = [];
    for (const el of share.querySelectorAll<HTMLElement>('.share-controls button, .share-controls input, .share-frame .share-pip')) {
      const r = el.getBoundingClientRect();
      if (r.width === 0 || r.height === 0) continue;
      const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
      out.push({
        name: el.getAttribute('aria-label') ?? el.className,
        own: hit !== null && el.contains(hit),
        enlarge: hit?.closest('.call-enlarge') != null,
        row: el.closest('.share-controls') !== null,
      });
    }
    return { opacity: getComputedStyle(controls).opacity, targets: out };
  });

  test('P2187 every control on the picture is its own hit target when shown, and the picture\'s when faded', async ({ browser }) => {
    test.setTimeout(120_000);
    const people: Person[] = [];
    try {
      const a = await person(browser, vw.alice);
      people.push(a);
      const b = await person(browser, vw.bob, { viewport: { width: 1440, height: 900 } });
      people.push(b);
      const c = await person(browser, vw.carol, { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
      people.push(c);
      await join(a);
      await join(b);
      await join(c);
      await share(a);
      await watching(b);
      await watching(c);

      for (const [p, sizes] of [[b, [[1440, 900], [800, 700]]], [c, [[390, 844], [360, 640]]]] as const) {
        for (const [width, height] of sizes) {
          await p.page.setViewportSize({ width, height });
          const where = `${String(width)}×${String(height)}`;
          let targets: Awaited<ReturnType<typeof hitTargets>>['targets'] = [];
          await whileShown(p.page, async () => {
            await shown(p.page, `${where}: a move brings the controls`);
            const read = await hitTargets(p.page);
            expect(read.opacity, `${where}: still shown when the targets were read`).toBe('1');
            targets = read.targets;
          });
          expect(targets.length, `${where}: the controls are there`).toBeGreaterThanOrEqual(3);
          expect(targets.filter((t) => !t.own), `${where}: shown, each control is what a press at its centre reaches`).toEqual([]);
          // Faded, nothing invisible in the row takes a press: it is the
          // picture's, which a tap there also wakes the controls with (the
          // pop-out is not in the row and stays).
          await expect.poll(() => controlsOpacity(p.page), { timeout: 10_000 }).toBe('0');
          const { targets: faded } = await hitTargets(p.page);
          expect(faded.filter((t) => t.row && (t.own || !t.enlarge)), `${where}: faded, a press at a control reaches the picture`).toEqual([]);
        }
      }
    } finally {
      for (const p of people) await leave(p);
    }
  });

  const faded = (page: Page) => expect.poll(() => controlsOpacity(page), { timeout: 10_000 });

  test('P2187 on touch a tap on a faded control only brings the row back; a second tap presses it', async ({ browser }) => {
    test.setTimeout(240_000);
    const people: Person[] = [];
    try {
      const a = await person(browser, vw.alice);
      people.push(a);
      const phone = await person(browser, vw.carol, { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
      people.push(phone);
      const tablet = await person(browser, vw.bob, { viewport: { width: 1024, height: 768 }, hasTouch: true });
      people.push(tablet);
      await join(a);
      await join(phone);
      await join(tablet);
      await share(a);
      await watching(phone);
      await watching(tablet);

      for (const p of [phone, tablet]) {
        const { page } = p;
        const view = shareView(page);
        const where = page.viewportSize()?.width === 390 ? '390×844' : '1024×768';
        const centre = async (control: Locator): Promise<[number, number]> => {
          const box = await control.boundingBox();
          if (box === null) throw new Error('control not drawn');
          return [box.x + box.width / 2, box.y + box.height / 2];
        };
        const mute = view.getByRole('button', { name: /^(Mute|Unmute) share$/ });
        const slider = view.getByRole('slider', { name: 'Share volume' });
        const full = view.getByRole('button', { name: 'Full screen' });
        const stop = view.getByRole('button', { name: 'Stop watching' });
        // The state each control would change.
        const state = (): Promise<string> => page.evaluate(() => {
          const v = document.querySelector('section[aria-label="Shared screen"]');
          const m = v?.querySelector('.share-controls button[aria-pressed]')?.getAttribute('aria-pressed') ?? '';
          const r = v?.querySelector<HTMLInputElement>('.share-controls input[type="range"]')?.value ?? '';
          return `${m}|${r}|${String(document.fullscreenElement !== null)}|${String(v !== null)}`;
        });
        for (const [name, control] of [['Mute', mute], ['volume', slider], ['Full screen', full]] as const) {
          await faded(page).toBe('0');
          const before = await state();
          const [x, y] = await centre(control);
          await watchRow(page);
          await page.touchscreen.tap(x, y);
          await page.waitForTimeout(700);
          expect(await state(), `${where}: the first tap on the faded ${name} presses nothing`).toBe(before);
          await broughtBack(page, `${where}: and brings the row back`);
          // The second tap is the one that lands on a shown row: on a slow
          // machine the row may have faded again, and that tap only wakes it.
          await expect(async () => {
            await watchRow(page);
            await page.touchscreen.tap(x, y);
            expect((await watchedRow(page))?.onlyWoke, `${where}: the tap on ${name} lands on a shown row`).toBe(false);
          }).toPass({ timeout: 20_000 });
          await page.waitForTimeout(700);
          if (name === 'Full screen') {
            // Headless may refuse the request; the tap must still reach the button.
            await page.evaluate(() => { void document.exitFullscreen().catch(() => undefined); });
          } else expect(await state(), `${where}: the second tap presses ${name}`).not.toBe(before);
          await page.waitForTimeout(300);
        }
        // The header action stays pressable even while the overlay is faded.
        await faded(page).toBe('0');
        const [x, y] = await centre(stop);
        await page.touchscreen.tap(x, y);
        await expect(view, `${where}: one tap on the header stops watching`).toHaveCount(0);
        await expect(tile(page, 'alice').getByRole('button', { name: 'Watch stream' })).toBeVisible();
      }
    } finally {
      for (const p of people) await leave(p);
    }
  });

  test('P2187 the press that wakes a faded row is a pure wake, on touch and with a mouse', async ({ browser }) => {
    test.setTimeout(180_000);
    const people: Person[] = [];
    try {
      const a = await person(browser, vw.alice);
      people.push(a);
      const touch = await person(browser, vw.bob, { viewport: { width: 1024, height: 768 }, hasTouch: true });
      people.push(touch);
      const mouse = await person(browser, vw.carol, { viewport: { width: 1440, height: 900 } });
      people.push(mouse);
      await join(a);
      await join(touch);
      await join(mouse);
      await share(a);
      await watching(touch);
      await watching(mouse);
      const back = (page: Page) => page.getByRole('button', { name: 'Back to grid' });
      const centreOf = async (control: Locator): Promise<[number, number]> => {
        const box = await control.boundingBox();
        if (box === null) throw new Error('control not drawn');
        return [box.x + box.width / 2, box.y + box.height / 2];
      };

      // Touch: a tap on the picture while faded wakes the row and does no more;
      // a quick second tap on a faded Mute share does not mute the share.
      const tp = touch.page;
      await faded(tp).toBe('0');
      const frame = await shareView(tp).locator('.share-frame').boundingBox();
      if (frame === null) throw new Error('no frame');
      await watchRow(tp);
      await tp.touchscreen.tap(frame.x + 40, frame.y + 40);
      await tp.waitForTimeout(600);
      await broughtBack(tp, 'a wake tap brings the row back');
      await expect(back(tp), 'a wake tap on the picture enlarges nothing').toHaveCount(0);
      await faded(tp).toBe('0');
      const touchMute = shareView(tp).getByRole('button', { name: /^(Mute|Unmute) share$/ });
      const [sx, sy] = await centreOf(touchMute);
      await tp.touchscreen.tap(sx, sy);
      await tp.waitForTimeout(80);
      await tp.touchscreen.tap(sx, sy);
      await tp.waitForTimeout(600);
      await expect(touchMute, 'a quick double tap on the faded control does not mute').toHaveAttribute('aria-pressed', 'false');
      await expect(back(tp)).toHaveCount(0);

      // A touch held 1.6 s on the faded Mute share is one press that wakes
      // and does no more, however long it is held.
      await faded(tp).toBe('0');
      const [hx, hy] = await centreOf(touchMute);
      const cdp = await tp.context().newCDPSession(tp);
      await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x: hx, y: hy }] });
      await tp.waitForTimeout(1600);
      await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
      await tp.waitForTimeout(600);
      await expect(touchMute, 'a long hold on the faded control does not mute').toHaveAttribute('aria-pressed', 'false');

      // Mouse resting on a faded control: its first press only wakes the row.
      const mp = mouse.page;
      const mute = shareView(mp).getByRole('button', { name: /^(Mute|Unmute) share$/ });
      await wakeShown(mp);
      const [mx, my] = await centreOf(mute);
      await mp.mouse.move(mx, my);
      await faded(mp).toBe('0');
      await watchRow(mp);
      await mp.mouse.down();
      await mp.mouse.up();
      await mp.waitForTimeout(500);
      await broughtBack(mp, 'a press on a faded control brings the row back');
      await expect(mute, 'the first press on a faded control presses nothing').toHaveAttribute('aria-pressed', 'false');
      await expect(back(mp)).toHaveCount(0);
      await mp.waitForTimeout(400);
      // A faded row takes no click, so none is made: wake it and click again.
      await whileShown(mp, () => mute.click({ timeout: 2000 }));
      await expect(mute, 'the next press is the control\'s').toHaveAttribute('aria-pressed', 'true');

      // A press released outside the share does not leave the next click swallowed.
      await mp.mouse.move(mx, my);
      await faded(mp).toBe('0');
      await mp.mouse.down();
      await mp.mouse.move(2, 2);
      await mp.mouse.up();
      await mp.waitForTimeout(700);
      await whileShown(mp, () => mute.click({ timeout: 2000 }));
      await expect(mute, 'a press released outside leaves nothing swallowed').toHaveAttribute('aria-pressed', 'false');

    } finally {
      for (const p of people) await leave(p);
    }
  });

  // Where the row does not fade (the overlay is the single share in an open
  // call view over 560 px tall), the first press on a control is the control's
  // however long the share has been left alone.
  test('P2187 outside the overlay the first press after a pause presses the control', async ({ browser }) => {
    test.setTimeout(240_000);
    const people: Person[] = [];
    try {
      const a = await person(browser, vw.alice);
      people.push(a);
      const phone = await person(browser, vw.carol, { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 });
      people.push(phone);
      const desk = await person(browser, vw.bob, { viewport: { width: 1000, height: 540 } });
      people.push(desk);
      await join(a);
      await join(phone);
      await join(desk);
      await share(a);
      await watching(phone);
      await watching(desk);
      const mute = (page: Page) => shareView(page).getByRole('button', { name: /^(Mute|Unmute) share$/ });
      const centreOf = async (control: Locator): Promise<[number, number]> => {
        await control.scrollIntoViewIfNeeded();
        const box = await control.boundingBox();
        if (box === null) throw new Error('control not drawn');
        return [box.x + box.width / 2, box.y + box.height / 2];
      };

      // Phone Chat stage: untouched for 4 s, one tap mutes.
      await showView(phone.page, 'Chat');
      await phone.page.waitForTimeout(4000);
      const [px, py] = await centreOf(mute(phone.page));
      await phone.page.touchscreen.tap(px, py);
      await expect(mute(phone.page), 'phone Chat: one tap after a pause mutes').toHaveAttribute('aria-pressed', 'true');

      // A short desktop window: the pointer resting on Mute, a second press unmutes.
      const dp = desk.page;
      const [dx, dy] = await centreOf(mute(dp));
      await dp.mouse.click(dx, dy);
      await expect(mute(dp)).toHaveAttribute('aria-pressed', 'true');
      await dp.waitForTimeout(4000);
      await dp.mouse.down();
      await dp.mouse.up();
      await expect(mute(dp), '1000×540: the press after a pause unmutes').toHaveAttribute('aria-pressed', 'false');
    } finally {
      for (const p of people) await leave(p);
    }
  });

  test('P2187 in a grid of two one click on a picture focuses it, after a pause too', async ({ browser }) => {
    test.setTimeout(240_000);
    const people: Person[] = [];
    try {
      const a = await person(browser, vw.alice);
      people.push(a);
      const b = await person(browser, vw.bob, { viewport: { width: 1440, height: 900 } });
      people.push(b);
      const c = await person(browser, vw.carol);
      people.push(c);
      await join(a);
      await join(b);
      await join(c);
      await share(a);
      await share(c);
      await tile(b.page, 'alice').getByRole('button', { name: 'Watch stream' }).click({ timeout: 30_000 });
      await tile(b.page, 'carol').getByRole('button', { name: 'Watch stream' }).click({ timeout: 30_000 });
      // Watch stream beside another stream puts it on the stage (issue
      // #2556): back to the grid of two, for the press to focus.
      await b.page.getByRole('button', { name: 'Back to grid' }).click();
      await expect(b.page.locator('.call-enlarge')).toHaveCount(2, { timeout: 30_000 });
      const picture = b.page.getByRole('button', { name: "Focus alice's screen", exact: true });
      const player = shareView(b.page).filter({ has: picture });
      await expect.poll(() => player.locator('video').evaluate((video) => (video as HTMLVideoElement).videoWidth), { timeout: 30_000 }).toBeGreaterThan(0);
      await picture.scrollIntoViewIfNeeded();
      const box = await picture.boundingBox();
      if (box === null) throw new Error('no picture');
      // Live stats can reflow the title during the pause. Aim well inside
      // the picture so that the pointer can stay put until the click.
      const point = { x: box.x + 8, y: box.y + box.height / 3 };
      await b.page.mouse.move(point.x, point.y);
      await expect(player).toHaveClass(/\bidle\b/);
      const hit = await picture.evaluate((el, { x, y }) => el.contains(document.elementFromPoint(x, y)), point);
      expect(hit, 'the resting pointer still hits the picture').toBe(true);
      await b.page.mouse.down();
      await b.page.mouse.up();
      await expect(b.page.locator('ul.call-grid.focus'), 'the click after a pause focuses the picture').toHaveCount(1);
    } finally {
      for (const p of people) await leave(p);
    }
  });

  test('P2187 after a pointer press on a control the row still fades; keyboard focus holds it', async ({ browser }) => {
    test.setTimeout(120_000);
    const people: Person[] = [];
    try {
      const a = await person(browser, vw.alice);
      people.push(a);
      const b = await person(browser, vw.bob, { viewport: { width: 1440, height: 900 } });
      people.push(b);
      await join(a);
      await join(b);
      await share(a);
      await watching(b);
      const view = shareView(b.page);
      await wakeShown(b.page);
      for (const control of [view.getByRole('button', { name: /^(Mute|Unmute) share$/ }), view.getByRole('slider', { name: 'Share volume' })]) {
        await whileShown(b.page, () => control.click({ timeout: 2000 }));
        await b.page.mouse.move(2, 2);
        await b.page.waitForTimeout(500);
        // The control still has focus, from the press, and the row fades anyway.
        await expect(control).toBeFocused();
        await faded(b.page).toBe('0');
      }
    } finally {
      for (const p of people) await leave(p);
    }
  });

  // Where "Tap to play sound" is, with the audio refused: wholly inside its
  // picture (a frame under 44 px tall gives it a smaller pill) and what a press
  // at its centre reaches.
  const tapGeometry = async (page: Page, where: string): Promise<void> => {
    await page.waitForTimeout(300);
    const taps = page.getByRole('button', { name: 'Tap to play sound' });
    await expect(taps.first(), where).toBeVisible({ timeout: 15_000 });
    for (let i = 0; i < await taps.count(); i += 1) {
      const tap = taps.nth(i);
      await tap.scrollIntoViewIfNeeded();
      const g = await tap.evaluate((el) => {
        const frame = el.closest('.share-frame');
        if (frame === null) throw new Error('the tap is not on a picture');
        const r = el.getBoundingClientRect();
        const f = frame.getBoundingClientRect();
        const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
        return {
          inFrame: r.left >= f.left - 1 && r.right <= f.right + 1 && r.top >= f.top - 1 && r.bottom <= f.bottom + 1,
          own: hit !== null && el.contains(hit),
          tall: r.height >= 44 - 1 || f.height < 44 + 4,
          size: [Math.round(r.width), Math.round(r.height), Math.round(f.width), Math.round(f.height)],
        };
      });
      const details = `${where}: ${JSON.stringify(g)}`;
      expect.soft(g.inFrame, `the tap is inside its picture, ${details}`).toBe(true);
      expect.soft(g.own, `a press at the tap's centre reaches it, ${details}`).toBe(true);
      expect.soft(g.tall, `the tap is a full target where the picture has room, ${details}`).toBe(true);
    }
  };
  // A real press starts the sound: the page lets its audio play, and the tap goes.
  const pressTap = async (page: Page, where: string, touch: boolean): Promise<void> => {
    await page.evaluate(() => { (window as unknown as { __blockShareSound?: boolean }).__blockShareSound = false; });
    const tap = page.getByRole('button', { name: 'Tap to play sound' }).first();
    await tap.scrollIntoViewIfNeeded();
    const box = await tap.boundingBox();
    if (box === null) throw new Error('no tap');
    const count = await page.getByRole('button', { name: 'Tap to play sound' }).count();
    if (touch) await page.touchscreen.tap(box.x + box.width / 2, box.y + box.height / 2);
    else await page.mouse.click(box.x + box.width / 2, box.y + box.height / 2);
    await expect(page.getByRole('button', { name: 'Tap to play sound' }), `${where}: a press starts the sound`).toHaveCount(count - 1);
  };
  const reblock = async (page: Page, name: string): Promise<void> => {
    await page.evaluate(() => { (window as unknown as { __blockShareSound?: boolean }).__blockShareSound = true; });
    await shareView(page).getByRole('button', { name: 'Stop watching' }).click();
    await tile(page, name).getByRole('button', { name: 'Watch stream' }).click({ timeout: 30_000 });
  };

  test('P2187 the tap to play sound is whole, on the picture and pressable in every layout, on a desktop', async ({ browser }) => {
    test.setTimeout(300_000);
    const people: Person[] = [];
    try {
      const a = await person(browser, vw.alice);
      people.push(a);
      const b = await person(browser, vw.bob, { viewport: { width: 1440, height: 900 } }, blockShareSound);
      people.push(b);
      const c = await person(browser, vw.carol);
      people.push(c);
      await join(a);
      await join(b);
      await join(c);
      await share(a);
      await watching(b);
      const page = b.page;
      for (const [w, h] of [[1440, 900], [1000, 540], [1280, 560]] as const) {
        await page.setViewportSize({ width: w, height: h });
        await tapGeometry(page, `single share ${String(w)}×${String(h)}`);
      }
      await pressTap(page, 'single share 1280×560', false);

      // A second stream: a grid of two, each with its own tap.
      await page.setViewportSize({ width: 1440, height: 900 });
      await share(c);
      await expect(page.locator('.call-share')).toHaveCount(2, { timeout: 30_000 });
      await reblock(page, 'alice');
      await tile(page, 'carol').getByRole('button', { name: 'Watch stream' }).click({ timeout: 30_000 });
      // Watch stream beside another stream put it on the stage (issue #2556).
      await page.getByRole('button', { name: 'Back to grid' }).click();
      for (const [w, h] of [[1440, 900], [1024, 768], [1920, 1080]] as const) {
        await page.setViewportSize({ width: w, height: h });
        await tapGeometry(page, `grid of two ${String(w)}×${String(h)}`);
      }

      // Focused: the enlarged picture and the strip.
      await page.setViewportSize({ width: 1440, height: 900 });
      // Its corner: the middle of the picture is the tap's.
      await page.locator('.call-enlarge').first().click({ position: { x: 8, y: 8 } });
      await expect(page.locator('ul.call-grid.focus')).toHaveCount(1);
      await tapGeometry(page, 'focused with a strip 1440×900');
      await pressTap(page, 'focused with a strip 1440×900', false);
    } finally {
      for (const p of people) await leave(p);
    }
  });

  test('P2187 the tap to play sound is whole, on the picture and pressable in every layout, on a phone', async ({ browser }) => {
    test.setTimeout(240_000);
    const people: Person[] = [];
    try {
      const a = await person(browser, vw.alice);
      people.push(a);
      const c = await person(browser, vw.carol, { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 }, blockShareSound);
      people.push(c);
      await join(a);
      await join(c);
      await share(a);
      await watching(c);
      const page = c.page;
      for (const [w, h] of [[390, 844], [360, 640]] as const) {
        await page.setViewportSize({ width: w, height: h });
        await tapGeometry(page, `phone Voice ${String(w)}×${String(h)}`);
      }
      await page.setViewportSize({ width: 390, height: 844 });
      await showView(page, 'Chat');
      // Keep the Chat controls on one line, with Stop watching in the header.
      // The picture's own height depends on what else the Chat view holds.
      for (const [w, h] of [[360, 740], [360, 640]] as const) {
        await page.setViewportSize({ width: w, height: h });
        const tops = await shareView(page).locator('.share-controls button, .share-controls input').evaluateAll((elements) => elements
          .map((el) => el.getBoundingClientRect()).filter((r) => r.width > 0).map((r) => Math.round(r.top + r.height / 2)));
        expect(Math.max(...tops) - Math.min(...tops), `phone Chat ${String(w)}×${String(h)}: the controls are one line`).toBeLessThanOrEqual(2);
      }
      for (const [w, h] of [[390, 844], [360, 740], [360, 640]] as const) {
        await page.setViewportSize({ width: w, height: h });
        await tapGeometry(page, `phone Chat ${String(w)}×${String(h)}`);
      }
      // Held sideways: wide enough for the desktop layout, 390 px tall.
      await page.setViewportSize({ width: 844, height: 390 });
      await tapGeometry(page, 'phone held sideways 844×390');
      await page.setViewportSize({ width: 360, height: 740 });
      await pressTap(page, 'phone Chat 360×740', true);
    } finally {
      for (const p of people) await leave(p);
    }
  });

  test('P2187 the tap to play sound is the picture\'s, the row stays one line and the waiting hint is not covered', async ({ browser }) => {
    test.setTimeout(120_000);
    const people: Person[] = [];
    try {
      const a = await person(browser, vw.alice);
      people.push(a);
      const b = await person(browser, vw.bob, { viewport: { width: 1440, height: 900 } }, blockShareSound);
      people.push(b);
      const c = await person(browser, vw.carol, { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 }, blockShareSound);
      people.push(c);
      await join(a);
      await join(b);
      await join(c);
      await share(a);
      await watching(b);
      await watching(c);

      for (const [p, sizes] of [[b, [[1440, 900], [800, 700]]], [c, [[390, 844], [360, 640]]]] as const) {
        for (const [width, height] of sizes) {
          await p.page.setViewportSize({ width, height });
          const where = `${String(width)}×${String(height)} with the sound waiting for a tap`;
          const tap = shareView(p.page).getByRole('button', { name: 'Tap to play sound' });
          await expect(tap, where).toBeVisible({ timeout: 15_000 });
          await tap.click({ trial: true });
          const g = await checkShare(p.page, where);
          expect.soft(g.oneLine, `${where}: the row is still one line`).toBe(true);
          // The tap is on the picture and not in the control row.
          const inRow = await shareView(p.page).locator('.share-controls').getByRole('button', { name: 'Tap to play sound' }).count();
          expect.soft(inRow, `${where}: the tap is not among the controls`).toBe(0);
          // While it waits the controls stay shown, however long the pause.
          await p.page.mouse.move(2, 2);
          await p.page.waitForTimeout(4500);
          expect.soft(await controlsOpacity(p.page), `${where}: the controls stay shown`).toBe('1');
        }
      }

      // The waiting hint ("Waiting for the picture", "Waiting for the stream
      // to come back") is drawn when the picture is not playing, a state
      // LiveKit does not hold still: so the page's own hint is drawn here as
      // ShareView draws it (same element and class), and must clear the row.
      for (const [p, sizes] of [[b, [[1440, 900], [720, 700]]], [c, [[390, 844], [360, 640]]]] as const) {
        for (const [width, height] of sizes) {
          await p.page.setViewportSize({ width, height });
          const where = `${String(width)}×${String(height)} waiting hint`;
          const g = await shareView(p.page).evaluate((share) => {
            const frame = share.querySelector('.share-frame');
            const controls = share.querySelector('.share-controls');
            if (frame === null || controls === null) throw new Error('no frame');
            const hint = document.createElement('p');
            hint.className = 'hint';
            hint.textContent = 'Waiting for the stream to come back';
            frame.append(hint);
            const h = hint.getBoundingClientRect();
            const c = controls.getBoundingClientRect();
            const f = frame.getBoundingClientRect();
            hint.remove();
            return { hintBottom: h.bottom, controlsTop: c.top, inFrame: h.top >= f.top - 1 && h.bottom <= f.bottom + 1 };
          });
          const details = JSON.stringify(g);
          expect.soft(g.inFrame, `${where}: the hint is inside the frame\n${details}`).toBe(true);
          expect.soft(g.hintBottom, `${where}: the hint is above the controls\n${details}`).toBeLessThanOrEqual(g.controlsTop + 1);
        }
      }
    } finally {
      for (const p of people) await leave(p);
    }
  });

  // The sharer's own stage (#2197): a live preview of the outgoing screen in
  // the watched share's frame, which Hide preview collapses to the title and
  // Stop sharing. The preview is the local capture the picker gave: the
  // instrument keeps it, and the video must play that very track.
  const keepCapture = async (page: Page): Promise<void> => { await page.addInitScript(() => {
    const w = window as unknown as { __capture: MediaStream | null };
    w.__capture = null;
    const devices = navigator.mediaDevices;
    const display = devices.getDisplayMedia.bind(devices);
    devices.getDisplayMedia = async (options?: DisplayMediaStreamOptions) => {
      const stream = await display(options);
      w.__capture = stream;
      return stream;
    };
  }); };
  const ownStage = (page: Page) => page.getByRole('region', { name: 'Your stream' });
  const preview = (page: Page) => ownStage(page).locator('video');
  // The preview plays the local capture's picture, not a copy or another track.
  const expectPlaysCapture = async (page: Page, where: string): Promise<void> => {
    await expect.poll(() => preview(page).evaluate((video: HTMLVideoElement) => {
      const w = window as unknown as { __capture: MediaStream | null };
      const mine = w.__capture?.getVideoTracks()[0];
      const shown = video.srcObject instanceof MediaStream ? video.srcObject.getVideoTracks()[0] : undefined;
      return {
        sameTrack: mine !== undefined && shown !== undefined && mine.id === shown.id,
        playing: video.readyState >= 2 && !video.paused && video.videoWidth > 0,
        muted: video.muted,
        sound: video.srcObject instanceof MediaStream ? video.srcObject.getAudioTracks().length : -1,
      };
    }), { message: `${where}: the preview plays the local capture`, timeout: 30_000 }).toEqual({ sameTrack: true, playing: true, muted: true, sound: 0 });
  };
  const measureOwn = (page: Page) => ownStage(page).evaluate((own) => {
      const stage = own.closest('.stage');
      const view = own.closest('.call-view, .call-stage') ?? stage;
      const tile = own.closest('li') ?? own;
      const video = own.querySelector('video');
      const frame = own.querySelector('.share-frame');
      const controls = own.querySelector('.share-controls');
      if (stage === null || view === null || controls === null) throw new Error('no stage layout boxes');
      const inside = (element: Element, outer: Element) => {
        const box = element.getBoundingClientRect();
        const bounds = outer.getBoundingClientRect();
        return box.width > 0 && box.height > 0 && box.left >= bounds.left - 1 && box.right <= bounds.right + 1 &&
          box.top >= bounds.top - 1 && box.bottom <= bounds.bottom + 1;
      };
      const onScreen = (element: Element) => {
        const box = element.getBoundingClientRect();
        return box.width > 0 && box.height > 0 && box.left >= -1 && box.top >= -1 && box.right <= window.innerWidth + 1 && box.bottom <= window.innerHeight + 1 && inside(element, view);
      };
      const buttons = [...controls.querySelectorAll('button')];
      const scroller = document.scrollingElement;
      return {
        tile: [Math.round(tile.getBoundingClientRect().width), Math.round(tile.getBoundingClientRect().height)],
        controlsSize: [Math.round(controls.getBoundingClientRect().width), Math.round(controls.getBoundingClientRect().height)],
        hasVideo: video !== null,
        hasFrame: frame !== null,
        fit: video === null ? '' : getComputedStyle(video).objectFit,
        videoInTile: video !== null && inside(video, tile) && inside(video, view),
        videoHeight: video?.getBoundingClientRect().height ?? 0,
        controlsInTile: inside(controls, tile),
        buttons: buttons.map((b) => b.textContent.trim() || b.getAttribute('aria-label')),
        buttonsOnScreen: buttons.length === 2 && buttons.every(onScreen),
        scrolls: view.scrollHeight > view.clientHeight + 1,
        viewExcess: view.scrollHeight - view.clientHeight,
        pageScrolls: scroller === null ? false : scroller.scrollHeight > scroller.clientHeight + 1,
        overflow: scroller === null ? 0 : scroller.scrollHeight - scroller.clientHeight,
      };
  });
  // The geometry of the sharer's tile (#2197): the preview is a thumbnail that
  // stays inside its tile, the page and the call view never scroll where
  // main's do not, and Stop sharing and the toggle are fully on screen.
  const checkOwn = async (page: Page, where: string, expectVideo: boolean) => {
    // The tile without its preview is what main drew: the preview may add no
    // scrolling to it (a layout that scrolls without it, such as a grid of many
    // tiles in a short window, is not the preview's doing).
    let base = { overflow: 0, scrolls: false, viewExcess: 0, tileHeight: 0, controlsHeight: 0 };
    if (expectVideo) {
      await ownStage(page).getByRole('button', { name: 'Hide preview of your screen' }).click();
      const hiddenTile = await measureOwn(page);
      base = { overflow: hiddenTile.overflow, scrolls: hiddenTile.scrolls, viewExcess: hiddenTile.viewExcess, tileHeight: hiddenTile.tile[1] ?? 0, controlsHeight: hiddenTile.controlsSize[1] ?? 0 };
      // The tile without its preview is main's: one row of buttons, never wrapped.
      expect.soft(base.controlsHeight, `the buttons do not wrap without the preview: ${where}\n${JSON.stringify(hiddenTile)}`).toBeLessThanOrEqual(54);
      await ownStage(page).getByRole('button', { name: 'Show preview of your screen' }).click();
      await expect(preview(page)).toHaveCount(1);
    }
    const g = await measureOwn(page);
    const details = `${where}\n${JSON.stringify(g)}`;
    expect.soft(g.hasVideo, `the preview is ${expectVideo ? 'drawn' : 'gone'}: ${details}`).toBe(expectVideo);
    expect.soft(g.hasFrame, `the frame is ${expectVideo ? 'drawn' : 'gone'}: ${details}`).toBe(expectVideo);
    if (expectVideo) {
      expect.soft(g.fit, details).toBe('contain');
      expect.soft(g.videoInTile, `the preview is inside its tile: ${details}`).toBe(true);
      expect.soft(g.videoHeight, `the preview has a picture's height: ${details}`).toBeGreaterThanOrEqual(40);
    }
    expect.soft(g.controlsInTile, `the controls are inside the tile: ${details}`).toBe(true);
    if (base.overflow === 0) expect.soft(g.buttonsOnScreen, `Stop sharing and the toggle are fully shown: ${details}`).toBe(true);
    // Never scrolling where the tile without its preview does not.
    expect.soft(g.overflow, `the page scrolls no more than without the preview (${String(base.overflow)}): ${details}`).toBeLessThanOrEqual(base.overflow);
    // The call view scrolls no more than it does without the preview, and the
    // tile is no taller than that one.
    expect.soft(g.viewExcess, `the call view scrolls no more than without the preview (${String(base.viewExcess)}): ${details}`).toBeLessThanOrEqual(Math.max(base.viewExcess, 1));
    if (expectVideo) expect.soft(g.tile[1], `the tile is no taller than without the preview (${String(base.tileHeight)}): ${details}`).toBeLessThanOrEqual(base.tileHeight + 1);
    return g;
  };
  const desktopSizes = [[1440, 900], [1366, 768], [1280, 720]] as const;

  test('P2197 the sharer sees a live preview of the outgoing screen, inside the stage, which can be hidden and shown', async ({ browser }) => {
    test.setTimeout(180_000);
    const people: Person[] = [];
    try {
      const a = await person(browser, vw.alice, { viewport: { width: 1440, height: 900 } }, keepCapture);
      people.push(a);
      await join(a);
      await share(a);
      await expectPlaysCapture(a.page, '1440×900');
      await checkOwn(a.page, '1440×900', true);
      // No sound of the share is played back to the sharer.
      await expect(a.page.locator('audio[aria-label$="stream audio"]')).toHaveCount(0);

      // Under the desktop strip, 1215×900.
      await a.page.setViewportSize({ width: 1215, height: 900 });
      await drawDesktopStrip(a.page);
      await checkOwn(a.page, '1215×900 under the desktop strip', true);
      await a.page.evaluate(() => { document.querySelector('.desktop-bar')?.remove(); });

      // 390×844 is a phone's, below.
      // Hide preview takes the video away, and Show preview brings it back, on
      // the same capture.
      const own = ownStage(a.page);
      // The title says what is shared, from the real capture's displaySurface
      // (#2197): Chromium's fake device reports one of the three kinds.
      await expect(own.locator('.share-title')).toContainText(/You · LIVE · (your entire screen|a window|a tab)/);
      await own.getByRole('button', { name: 'Hide preview of your screen' }).click();
      await expect(preview(a.page)).toHaveCount(0);
      await expect(own.getByRole('button', { name: 'Show preview of your screen' })).toHaveText('Show preview');
      await expect(own.getByRole('button', { name: 'Stop sharing' })).toBeVisible();
      await checkOwn(a.page, 'hidden at 1440×900', false);
      await own.getByRole('button', { name: 'Show preview of your screen' }).click();
      await expect(preview(a.page)).toHaveCount(1);
      await expectPlaysCapture(a.page, 'shown again');
      await checkOwn(a.page, 'shown again at 1440×900', true);

      // The choice is the session's: hidden, it stays hidden when the stage is
      // drawn again (a second share later).
      await own.getByRole('button', { name: 'Hide preview of your screen' }).click();
      await own.getByRole('button', { name: 'Stop sharing' }).click();
      await expect(own).toHaveCount(0, { timeout: 30_000 });
      await share(a);
      await expect(preview(a.page)).toHaveCount(0);
      await own.getByRole('button', { name: 'Show preview of your screen' }).click();
      await expectPlaysCapture(a.page, 'second share');

      // Stop sharing leaves no preview, and no frozen last frame, behind.
      await own.getByRole('button', { name: 'Stop sharing' }).click();
      await expect(own).toHaveCount(0, { timeout: 30_000 });
      await expect(a.page.locator('video[aria-label="Preview of your screen"]')).toHaveCount(0);
      await expectClean(a);
    } finally {
      for (const p of people) await leave(p);
    }
  });

  test('P2197 the sharer\'s preview fits every desktop size, alone, with a camera and beside another share', async ({ browser }) => {
    test.setTimeout(240_000);
    const people: Person[] = [];
    try {
      const a = await person(browser, vw.alice, { viewport: { width: 1440, height: 900 } }, keepCapture);
      people.push(a);
      await join(a);
      await share(a);
      await expectPlaysCapture(a.page, 'alone');
      for (const [w, h] of desktopSizes) {
        await a.page.setViewportSize({ width: w, height: h });
        await checkOwn(a.page, `alone ${String(w)}×${String(h)}`, true);
      }
      // The compact strip: the same tile, one row of buttons, no taller with
      // the preview than without.
      await a.page.getByRole('button', { name: 'Compact', exact: true }).click();
      await expect(a.page.locator('.call-view.compact')).toHaveCount(1);
      await checkOwn(a.page, 'alone, compact', true);
      // The strip's thumbnail keeps its 6rem width at the strip's height: the
      // full tile's aspect ratio is not the strip's (#2864).
      const stripFrame = await ownStage(a.page).locator('.share-frame').boundingBox();
      expect(stripFrame?.width ?? 0, 'the compact thumbnail is 6rem wide').toBeGreaterThanOrEqual(95);
      expect(stripFrame?.height ?? 0, 'the compact thumbnail is the strip\'s height').toBeLessThanOrEqual(45);
      await a.page.getByRole('button', { name: 'Expand', exact: true }).click();
      await expect(a.page.locator('.call-view.compact')).toHaveCount(0);

      await a.page.setViewportSize({ width: 1215, height: 900 });
      await drawDesktopStrip(a.page);
      await checkOwn(a.page, 'alone 1215×900 under the desktop strip', true);
      await a.page.evaluate(() => { document.querySelector('.desktop-bar')?.remove(); });

      await camera(a, true);
      for (const [w, h] of desktopSizes) {
        await a.page.setViewportSize({ width: w, height: h });
        await checkOwn(a.page, `with a camera ${String(w)}×${String(h)}`, true);
      }
      await camera(a, false);

      const b = await person(browser, vw.bob, { viewport: { width: 1440, height: 900 } });
      people.push(b);
      await join(b);
      await share(b);
      await expect(tile(a.page, 'bob')).toBeVisible({ timeout: 30_000 });
      for (const [w, h] of desktopSizes) {
        await a.page.setViewportSize({ width: w, height: h });
        await checkOwn(a.page, `beside another share ${String(w)}×${String(h)}`, true);
      }
      // Under the desktop strip, beside another share: the tile is narrow, and
      // its row stays one line, no taller than without the preview.
      await a.page.setViewportSize({ width: 1215, height: 900 });
      await drawDesktopStrip(a.page);
      await checkOwn(a.page, 'beside another share 1215×900 under the desktop strip', true);
    } finally {
      for (const p of people) await leave(p);
    }
  });

  test('P2197 the sharer\'s preview fits a phone alone and beside another share, and the page does not scroll', async ({ browser }) => {
    test.setTimeout(240_000);
    const people: Person[] = [];
    try {
      const c = await person(browser, vw.carol, { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 }, keepCapture);
      people.push(c);
      await join(c);
      await share(c);
      await expectPlaysCapture(c.page, 'phone');
      for (const [w, h] of [[390, 844], [360, 640]] as const) {
        await c.page.setViewportSize({ width: w, height: h });
        await checkOwn(c.page, `phone alone ${String(w)}×${String(h)}`, true);
      }
      const b = await person(browser, vw.bob, { viewport: { width: 1440, height: 900 } });
      people.push(b);
      await join(b);
      await share(b);
      await expect(tile(c.page, 'bob')).toBeVisible({ timeout: 30_000 });
      for (const [w, h] of [[390, 844], [360, 640]] as const) {
        await c.page.setViewportSize({ width: w, height: h });
        await checkOwn(c.page, `phone beside another share ${String(w)}×${String(h)}`, true);
      }
    } finally {
      for (const p of people) await leave(p);
    }
  });

  // The preview plays the raw capture, never through the SDK's attach(): that
  // registers livekit-client's visibility handler, which on a phone restarts a
  // disabled, muted or ended track with getUserMedia({ video }), putting the
  // camera into the share while the page says it shares the screen.
  test('P2197 the preview never lets a phone\'s visibility change swap the camera into the share', async ({ browser }) => {
    test.setTimeout(120_000);
    const people: Person[] = [];
    try {
      const iphone = 'Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1';
      const count = async (page: Page): Promise<void> => {
        await page.addInitScript(() => {
          const w = window as unknown as { __videoAsks: number };
          w.__videoAsks = 0;
          const devices = navigator.mediaDevices;
          const user = devices.getUserMedia.bind(devices);
          devices.getUserMedia = (constraints?: MediaStreamConstraints) => {
            if (constraints?.video !== undefined && constraints.video !== false) w.__videoAsks++;
            return user(constraints);
          };
        });
        await keepCapture(page);
      };
      const c = await person(browser, vw.carol, { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, userAgent: iphone }, count);
      people.push(c);
      await join(c);
      await share(c);
      await expectPlaysCapture(c.page, 'iPhone');
      const asks = (): Promise<number> => c.page.evaluate(() => (window as unknown as { __videoAsks: number }).__videoAsks);
      expect(await asks()).toBe(0);
      // The page goes to the background and returns while the capture is
      // disabled, as a phone's lock can leave it.
      await c.page.evaluate(async () => {
        const w = window as unknown as { __capture: MediaStream | null };
        let state: DocumentVisibilityState = 'visible';
        Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => state });
        const track = w.__capture?.getVideoTracks()[0];
        if (track === undefined) throw new Error('no capture');
        track.enabled = false;
        state = 'hidden';
        document.dispatchEvent(new Event('visibilitychange'));
        await new Promise((resolve) => setTimeout(resolve, 6000));
        state = 'visible';
        document.dispatchEvent(new Event('visibilitychange'));
        await new Promise((resolve) => setTimeout(resolve, 1500));
        track.enabled = true;
      });
      expect(await asks(), 'no camera was asked for').toBe(0);
      await expectPlaysCapture(c.page, 'iPhone after the page came back');
    } finally {
      for (const p of people) await leave(p);
    }
  });

  test('P2197 the sharer\'s preview fits a phone, in Voice', async ({ browser }) => {
    test.setTimeout(120_000);
    const people: Person[] = [];
    try {
      const c = await person(browser, vw.carol, { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, deviceScaleFactor: 2 }, keepCapture);
      people.push(c);
      await join(c);
      await share(c);
      await expectPlaysCapture(c.page, 'phone');
      await checkOwn(c.page, '390×844 phone', true);
      await ownStage(c.page).getByRole('button', { name: 'Hide preview of your screen' }).click();
      await checkOwn(c.page, '390×844 phone, hidden', false);
      await ownStage(c.page).getByRole('button', { name: 'Stop sharing' }).click();
      await expect(ownStage(c.page)).toHaveCount(0, { timeout: 30_000 });
    } finally {
      for (const p of people) await leave(p);
    }
  });

  test('all six call workspace scenarios', async ({ browser }) => {
    test.setTimeout(180_000);
    const people: Person[] = [];
    try {
      const a = await person(browser, vw.alice);
      const b = await person(browser, vw.bob, { viewport: { width: 1440, height: 900 } });
      const c = await person(browser, vw.carol);
      people.push(a, b, c);
      await join(a);
      await join(b);
      await join(c);

      // 1. Five text-channel switches include a channel with no voice, an
      // archived channel and the way back. Voice and the media identity hold.
      await share(a);
      await watching(b);
      const before = await kept(b.page);
      const voiceBefore = await voiceSnapshot(b.page);
      expect(before.same).toBe(true);
      for (const channel of ['workspace-text', 'voice-room', 'workspace-archived', 'workspace-text', 'voice-room']) {
        await openWorkspaceChannel(b.page, channel);
        await expect(channelButton(b.page, channel)).toHaveAttribute('aria-current', 'true');
        expect(await voiceSnapshot(b.page)).toEqual(voiceBefore);
        expect(await kept(b.page)).toEqual(before);
      }
      const frames = await inbound(b.page);
      await expect.poll(() => inbound(b.page), { timeout: 15_000 }).toBeGreaterThan(frames);

      // 2. Compact is docked, leaves at least 60% of the centre for the log,
      // names the call and sharer, opens the voice channel, and expands in place.
      await openChannel(b.page, 'workspace-text');
      const compact = call(b.page).getByRole('button', { name: 'Compact', exact: true });
      await compact.focus();
      await b.page.keyboard.press('Enter');
      const expand = call(b.page).getByRole('button', { name: 'Expand', exact: true });
      await expect(expand).toBeFocused();
      await expect(expand).toHaveAttribute('aria-pressed', 'true');
      await expect(call(b.page).locator('.call-context')).toContainText('#voice-room');
      await expect(call(b.page).locator('.call-context')).toContainText('Sharing: alice');
      await b.page.setViewportSize({ width: 1280, height: 800 });
      const room = await b.page.locator('.centre').evaluate((centre) => {
        const log = centre.querySelector('.log-wrap');
        const stage = centre.querySelector('.stage');
        const conversation = centre.querySelector('.conversation');
        if (log === null || stage === null || conversation === null) throw new Error('no workspace boxes');
        const parts = ['.call-head', '.call-grid', '.share-view', '.share-frame', '.share-controls'].map((selector) => [selector, stage.querySelector(selector)?.getBoundingClientRect().height ?? 0]);
        return { centre: centre.getBoundingClientRect().height, log: log.getBoundingClientRect().height, stage: stage.getBoundingClientRect().height, conversation: conversation.getBoundingClientRect().height, parts };
      });
      expect(room.log / room.centre, JSON.stringify(room)).toBeGreaterThanOrEqual(0.6);
      const docked = await b.page.locator('.stage').evaluate((stage) => {
        const conversation = document.querySelector('.conversation');
        if (conversation === null) throw new Error('no conversation');
        return stage.getBoundingClientRect().bottom <= conversation.getBoundingClientRect().top + 1;
      });
      expect(docked, 'the strip never overlaps the conversation').toBe(true);
      await call(b.page).getByRole('button', { name: '#voice-room', exact: true }).click();
      await expect(channelButton(b.page, 'voice-room')).toHaveAttribute('aria-current', 'true');
      expect(await voiceSnapshot(b.page)).toEqual(voiceBefore);
      expect(await kept(b.page)).toEqual(before);
      const compactFrames = await inbound(b.page);
      await expect.poll(() => inbound(b.page), { timeout: 15_000 }).toBeGreaterThan(compactFrames);
      await b.page.setViewportSize({ width: 1440, height: 900 });
      await expand.focus();
      await b.page.keyboard.press('Enter');
      await expect(call(b.page).getByRole('button', { name: 'Compact', exact: true })).toBeFocused();
      expect(await kept(b.page)).toEqual(before);
      const expandedFrames = await inbound(b.page);
      await expect.poll(() => inbound(b.page), { timeout: 15_000 }).toBeGreaterThan(expandedFrames);

      // 3. In a three-person call, Carol speaks and her camera goes off and on.
      // Bob chose Show video and Compact; neither event changes that choice.
      await camera(c, true);
      await voice(b.page).getByRole('button', { name: 'Show video (1)' }).click();
      await expect.poll(() => keptCamera(b.page)).toBe(true);
      await call(b.page).getByRole('button', { name: 'Compact', exact: true }).click();
      await expect(call(b.page)).toHaveClass(/compact/);
      expect(await keptCamera(b.page)).toBe(true);
      await call(b.page).getByRole('button', { name: 'Expand', exact: true }).click();
      expect(await keptCamera(b.page)).toBe(true);
      await call(b.page).getByRole('button', { name: 'Compact', exact: true }).click();
      expect(await keptCamera(b.page)).toBe(true);
      await c.page.getByRole('heading', { name: 'Conch' }).click();
      await c.page.keyboard.down('Backquote');
      await expect(call(b.page).locator('.call-context')).toContainText('Speaking: carol', { timeout: 5000 });
      await c.page.keyboard.up('Backquote');
      await camera(c, false);
      await expect(call(b.page)).toHaveClass(/compact/);
      await camera(c, true);
      await expect(call(b.page)).toHaveClass(/compact/);
      // Keep watching without the camera subscription for the share-end path.
      await call(b.page).getByRole('button', { name: 'Expand', exact: true }).click();
      await call(b.page).getByRole('button', { name: 'Hide video', exact: true }).click();
      await call(b.page).getByRole('button', { name: 'Compact', exact: true }).click();
      expect(await kept(b.page)).toEqual(before);

      // 4. On a phone with reduced motion, the compact share leaves the composer
      // reachable, names the call and statuses, announces each toggle once,
      // keeps decoded frames flowing, has 44 px controls and runs no animation.
      // Under Chat the expanded stage is the stream alone (issue #1028), so
      // Compact is the Voice view's header's, and Expand the compact strip's.
      await b.page.emulateMedia({ reducedMotion: 'reduce' });
      await b.page.setViewportSize({ width: 390, height: 844 });
      await openChannel(b.page, 'workspace-text');
      const phoneStage = b.page.locator('.call-stage.compact');
      await expect(phoneStage.locator('.call-head')).toBeVisible();
      await expect(phoneStage.locator('.call-context')).toContainText('#voice-room');
      await expect(phoneStage.locator('.call-context')).toContainText('Sharing: alice');
      // The tooltip keeps the microphone; the chip is gone (issue #2198).
      await expect(phoneStage.locator('.voice-sub')).toHaveAttribute('title', /Microphone in use/);
      await expect(phoneStage.locator('.voice-sub')).not.toContainText('Microphone in use');
      await expect(phoneStage.locator('.voice-sub')).toContainText('Push to talk: not sending');
      // The header's text is on screen, not only in the DOM: every piece of
      // the context and status rows lies inside the 390 px viewport.
      const offscreen = await phoneStage.locator('.call-context > *, .voice-sub > *').evaluateAll((parts) => parts
        .map((part) => ({ text: part.textContent, box: part.getBoundingClientRect() }))
        .filter(({ box }) => box.width > 0 && (box.left < 0 || box.right > window.innerWidth))
        .map(({ text, box }) => `${text} (${String(Math.round(box.left))}..${String(Math.round(box.right))})`));
      expect(offscreen, 'header parts outside the viewport').toEqual([]);
      await phoneStage.getByRole('button', { name: '#voice-room', exact: true }).click();
      await expectComposerShown(b.page);
      await phoneStage.getByRole('button', { name: 'Expand', exact: true }).click();
      await expect(b.page.getByText('Call view expanded.', { exact: true })).toHaveCount(1);
      await expect(shareView(b.page)).toBeVisible();
      await expect(b.page.locator('.stage').getByRole('button', { name: 'Compact', exact: true })).toHaveCount(0);
      await showView(b.page, 'Voice');
      // The open view's header is one line that may end in an ellipsis: each
      // part of it lies inside the 390 px viewport, cut short or not.
      const outside = await call(b.page).locator('.call-title, .call-context, .call-controls > *').evaluateAll((parts) => parts
        .map((part) => ({ text: part.textContent, box: part.getBoundingClientRect() }))
        .filter(({ box }) => box.width > 0 && (box.left < 0 || box.right > window.innerWidth))
        .map(({ text, box }) => `${text} (${String(Math.round(box.left))}..${String(Math.round(box.right))})`));
      expect(outside, 'open header parts outside the viewport').toEqual([]);
      await expect(call(b.page).locator('.call-context')).toHaveAttribute('title', /^#voice-room · Sharing: alice/);
      await call(b.page).getByRole('button', { name: 'Compact', exact: true }).click();
      await expect(b.page.getByText('Call view compact.', { exact: true })).toHaveCount(1);
      await showView(b.page, 'Chat');
      await expect(phoneStage.getByRole('button', { name: 'Expand', exact: true })).toBeVisible();
      await expectComposerShown(b.page);
      const phoneFrames = await inbound(b.page);
      await expect.poll(() => inbound(b.page), { timeout: 15_000 }).toBeGreaterThan(phoneFrames);
      expect(await b.page.locator('.stage').evaluate((stage) => stage.getAnimations({ subtree: true }).length)).toBe(0);
      const targets = await b.page.locator('.stage button').evaluateAll((buttons) => buttons.map((button) => {
        const box = button.getBoundingClientRect();
        return { name: button.textContent, width: box.width, height: box.height };
      }));
      expect(targets.length).toBeGreaterThan(0);
      for (const target of targets) {
        expect(target.width, `${target.name} width`).toBeGreaterThanOrEqual(44);
        expect(target.height, `${target.name} height`).toBeGreaterThanOrEqual(44);
      }
      expect(await kept(b.page)).toEqual(before);
      await b.page.setViewportSize({ width: 1440, height: 900 });
      await b.page.emulateMedia({ reducedMotion: 'no-preference' });

      // 5a. Alice's stopped-sharing note stays visible while Carol's stream
      // holds compact open. The last stream ending closes it; with no share or
      // chosen camera view, Carol's camera cannot open the stage by itself.
      await share(c);
      await tile(b.page, 'carol').getByRole('button', { name: 'Watch stream' }).click({ timeout: 30_000 });
      await expect(shareView(b.page)).toHaveCount(2, { timeout: 30_000 });
      await voice(a.page).getByRole('button', { name: 'Stop sharing' }).click();
      await expect(shareView(b.page)).toHaveCount(1, { timeout: 20_000 });
      await expect(call(b.page)).toHaveClass(/compact/);
      // Where the stage was, not in the strip (issue #2198, UI-stream-5).
      await expect(b.page.locator('.stage').getByRole('status').filter({ hasText: 'alice stopped sharing.' })).toBeVisible();
      await voice(c.page).getByRole('button', { name: 'Stop sharing' }).click();
      await expect(shareView(b.page)).toHaveCount(0, { timeout: 20_000 });
      await expect(call(b.page)).toHaveCount(0);
      await camera(c, false);
      await camera(c, true);
      await expect(call(b.page)).toHaveCount(0);
      await expect(shareView(b.page)).toHaveCount(0);

      // 5b. Bob's compact choice survives watching again. Revoking use_camera
      // ends his own camera element and keeps the explanation visible beside
      // the compact share. An operator's voice removal then closes the stage.
      await share(a);
      await watching(b);
      await expect(call(b.page)).toHaveClass(/compact/);
      await camera(b, true);
      await expect(call(b.page)).toHaveClass(/compact/);
      await expect(call(b.page).getByLabel('Your camera')).toBeVisible({ timeout: 30_000 });
      await memberCamera(false);
      try {
        await expect(call(b.page).getByLabel('Your camera')).toHaveCount(0, { timeout: 10_000 });
        await expect(call(b.page)).toHaveClass(/compact/);
        await expect(voice(b.page).getByText('Camera is not allowed for you.', { exact: true })).toBeVisible({ timeout: 10_000 });
        await expect(voice(b.page)).not.toContainText('Sending video');
      } finally {
        await memberCamera(true);
      }
      await call(b.page).getByRole('button', { name: 'Expand', exact: true }).click();
      await call(b.page).getByRole('button', { name: 'Hide video', exact: true }).click();
      await call(b.page).getByRole('button', { name: 'Compact', exact: true }).click();
      const removed = await vw.api(vw.operator, 'DELETE', `/v1/channels/${vw.channel}/voice/participants/${String(b.member.id)}`);
      expect(removed.status, removed.text).toBe(204);
      await expect(call(b.page)).toHaveCount(0, { timeout: 30_000 });
      await expect(shareView(b.page)).toHaveCount(0);
      await expect(voice(b.page)).toContainText('You were removed from voice');
      await expect(voice(b.page)).not.toContainText('Connected · #voice-room');

      // 5c. Disabling the viewer's account also closes a compact stage.
      const dave = await vw.addMember('dave');
      const d = await person(browser, dave);
      people.push(d);
      await join(d);
      await watching(d);
      await call(d.page).getByRole('button', { name: 'Compact', exact: true }).click();
      await expect(call(d.page)).toHaveClass(/compact/);
      await expectClean(d);

      // Disabling Dave rotates the room (#516). If signaling drops before
      // LiveKit's room-deleted message arrives, the SDK can retry the retired
      // room and Chromium can log its 404. Capture only the surviving pages'
      // browser log entries from the disable through their fresh joins.
      const renewing = await Promise.all([a, c].map(async (p) => {
        await p.watch.settled();
        return { p, logFrom: p.watch.browserLog.length, tokensBefore: p.watch.conchdTokens.length };
      }));
      // Stop sharing is available during resumption. If Alice still holds the
      // old claim locally, releasing it can race conchd retiring the room.
      // Allow the resulting 409 only for that claim, on Alice's page, and only
      // if rotation ended it and the server has no replacement claim to stop.
      const voicePath = `/v1/channels/${encodeURIComponent(vw.channel)}/voice`;
      const aliceShare = async () => {
        const presence = await vw.api(a.member.token, 'GET', `${voicePath}?schema=${voicePresenceV2Schema}`);
        expect(presence.status, presence.text).toBe(200);
        const { rooms, share_ended } = JSON.parse(presence.text) as VoicePresenceV2;
        const active = rooms.flatMap((room) => room.participants)
          .find((participant) => participant.principal_id === a.member.id && participant.sharing)?.share_started_at;
        return { active, ended: share_ended };
      };
      const { active: startedAt } = await aliceShare();
      if (startedAt === undefined) throw new Error("Alice's current share is missing before room rotation");
      const shareUrl = new URL(`${voicePath}/share`, vw.origin);
      const releaseUrl = (claim: string) => {
        const url = new URL(shareUrl);
        url.searchParams.set('started_at', claim);
        return url.href;
      };
      const shareRequests: Request[] = [];
      const onShareRequest = (request: Request) => {
        const url = new URL(request.url());
        if (url.origin === shareUrl.origin && url.pathname === shareUrl.pathname) shareRequests.push(request);
      };
      a.page.on('request', onShareRequest);
      await vw.disable(dave);
      const renewed = await Promise.all(renewing.map(async ({ p, logFrom, tokensBefore }) => {
        await expect.poll(() => p.watch.conchdTokens.length, { timeout: 30_000 }).toBeGreaterThan(tokensBefore);
        await expect(voice(p.page)).toContainText('Connected · #voice-room', { timeout: 30_000 });
        await p.watch.settled();
        const log = p.watch.browserLog.slice(logFrom).filter(({ text }) =>
          text.endsWith("' failed: Error during WebSocket handshake: Unexpected response code: 404"));
        return { p, log };
      }));
      await expect(call(d.page)).toHaveCount(0, { timeout: 30_000 });
      await expect(shareView(d.page)).toHaveCount(0);
      const { active: beforeStop } = await aliceShare();
      const stopSharing = voice(a.page).getByRole('button', { name: 'Stop sharing' });
      const retiredRelease = await watchRetiredShareRelease(stopSharing, releaseUrl(startedAt), a.watch.console);
      const stopFrom = shareRequests.length;
      await stopSharing.click();
      await expect(voice(a.page).getByRole('button', { name: 'Share screen', exact: true })).toBeEnabled();
      // A claim already on its way can land after the button changes back.
      // Let conchd answer it before using presence to decide which share ended.
      await Promise.all(shareRequests.filter((request) => request.method() === 'POST').map((request) => request.response()));
      await expect.poll(async () => {
        const { active, ended } = await aliceShare();
        return active === undefined ? ended : undefined;
      }, { timeout: 15_000, message: "Alice's share ended after Stop sharing" }).toBeDefined();
      const { active, ended } = await aliceShare();
      expect(active, "Alice's active share after Stop sharing").toBeUndefined();
      if (ended === undefined) throw new Error("Alice's share end is missing after Stop sharing");
      const endedByRotation = beforeStop === undefined && ended.started_at === startedAt && ended.reason === 'rotated';
      if (!endedByRotation) {
        expect(ended.reason, "Alice's replacement share end reason").toBe('self');
        expect(ended.started_at).not.toBe(startedAt);
        if (beforeStop !== undefined) expect(ended.started_at).toBe(beforeStop);
        const replacementUrl = releaseUrl(ended.started_at);
        await expect.poll(async () => {
          const release = shareRequests.slice(stopFrom).find((request) =>
            request.method() === 'DELETE' && request.url() === replacementUrl);
          return (await release?.response())?.status();
        }, { message: "Alice's replacement share release status" }).toBe(204);
      }
      await a.watch.settled();
      a.page.off('request', onShareRequest);
      const retiredShareError = await retiredRelease();

      // 6. Check every context for unexpected console, policy, request and
      // secret failures. Dave's check ran before disablement, whose 401s are
      // expected.
      await expectClean(b);
      for (const { p, log } of renewed) await expectClean(p, log, p === a && endedByRotation ? retiredShareError : undefined);
    } finally {
      for (const p of people) await leave(p);
    }
  });
});
