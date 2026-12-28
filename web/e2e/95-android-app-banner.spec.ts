// Issue #2889: Android's browser (and the PWA installed from it) is offered
// this server's Android app by a band over the top bar. On the two phones of
// the voice-strip audit, 390×844 and 320×640, the band fits the window, its two
// controls are 44 px each way, it covers neither the composer nor the main
// navigation nor the Voice view's Join voice, Invite someone's form opens
// under the top bar and leaves its buttons reachable, and a dismissal outlasts
// a reload. On an Android tablet and a phone on its side (the wide layout) the
// band fits and covers nothing either. With LiveKit (Docker) the band is gone while in voice, so the strip
// keeps the room, and comes back after leaving.
//
// The suite's conchd is a development build, whose /get-conch links to the release list.
// Tests for the Android-specific band rewrite /healthz to report a release,
// as 54-update-notice fakes an upgrade. This is Chromium with
// an Android user agent and an emulated phone, not a real phone: the device
// check stays a by-hand item.
import { devices, type BrowserContextOptions, type Locator, type Page } from '@playwright/test';
import { closeAll, expect, expectFits, mainNav, openChannel, phoneSizes, showView, signIn, test } from './fixtures';
import { dockerAvailable, startVoiceWorld, type VoiceWorld } from './voice-world';

const androidAgent = 'Mozilla/5.0 (Linux; Android 14; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36';
const releaseVersion = 'v0.1.0-alpha.28';
const bannerName = 'Get the Conch Android app';

const sizes = phoneSizes.filter(([size]) => size === '390×844' || size === '320×640');
const android = (options: BrowserContextOptions): BrowserContextOptions => ({ ...options, userAgent: androidAgent });
const pixel = { ...devices['Pixel 7'], viewport: { width: 390, height: 844 } };

test('P2960 an installed Android web app keeps downloads after a reload and dismissal', async ({ meet, world }) => {
  const { context, page } = await meet(pixel);
  await page.addInitScript(() => {
    const match = window.matchMedia.bind(window);
    window.matchMedia = (query) => {
      const result = match(query);
      if (query === '(display-mode: standalone)') Object.defineProperty(result, 'matches', { value: true });
      return result;
    };
  });
  await asRelease(page);
  await page.goto(world.appUrl);
  await expect(page.getByRole('link', { name: bannerName })).toHaveAttribute('href', '/get-conch');
  expect(await page.evaluate(() => matchMedia('(display-mode: standalone)').matches)).toBe(true);
  await page.evaluate(async () => {
    await navigator.serviceWorker.register('/app/sw.js', { scope: '/app/', updateViaCache: 'none' });
    await navigator.serviceWorker.ready;
    const cache = await caches.open('old-app-fixture');
    await cache.put('/app/', new Response('Old app shell', { headers: { 'Content-Type': 'text/html' } }));
    await cache.put('/get-conch', new Response('Old download page', { headers: { 'Content-Type': 'text/html' } }));
  });
  await signIn(page, world, world.tokens.browser, 'browser-test');
  const band = page.getByRole('region', { name: bannerName });
  await expect(band).toBeVisible();
  await expect(page.getByRole('region', { name: 'Get the desktop app' })).toHaveCount(0);
  await band.getByRole('button', { name: 'Dismiss Android app banner' }).tap();
  const app = await page.reload();
  expect(app?.fromServiceWorker()).toBe(false);
  expect(app?.headers()['cache-control']).toBe('no-store');
  expect(await page.evaluate(() => navigator.serviceWorker.controller !== null)).toBe(true);
  await expect(band).toHaveCount(0);

  await page.getByRole('button', { name: /^Settings/ }).tap();
  const settings = page.getByRole('dialog', { name: 'Settings' });
  await expect(settings.getByRole('link', { name: 'Get the desktop app' })).toHaveCount(0);
  const [downloads] = await Promise.all([
    context.waitForEvent('page'),
    settings.getByRole('link', { name: 'Get the apps' }).tap(),
  ]);
  await expect(downloads.getByRole('article').first()).toHaveAccessibleName('Android');
  await expect(downloads.getByRole('link', { name: 'Find Android releases' })).toHaveAttribute('href', 'https://github.com/njdaniel/conch/releases');
});

test('P2960 Android desktop-site mode offers both Android and desktop downloads', async ({ meet, world }) => {
  const { context, page } = await meet({
    ...pixel,
    isMobile: false,
    viewport: { width: 980, height: 844 },
    userAgent: 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/135.0.0.0 Safari/537.36',
  });
  await page.goto(world.appUrl);
  await expect(page.getByRole('link', { name: 'Get Conch for Android or desktop' })).toHaveAttribute('href', '/get-conch?platform=all');
  await signIn(page, world, world.tokens.browser, 'browser-test');
  const choice = page.getByRole('region', { name: 'Get Conch for Android or desktop' });
  await expect(choice).toBeVisible();
  await expect(page.getByRole('region', { name: 'Get the desktop app' })).toHaveCount(0);
  const [downloads] = await Promise.all([
    context.waitForEvent('page'),
    choice.getByRole('link', { name: 'Choose an app' }).tap(),
  ]);
  const platforms = downloads.getByRole('navigation', { name: 'Choose a platform' });
  await expect(platforms.getByRole('link', { name: 'Android' })).toBeInViewport();
  await expect(platforms.getByRole('link', { name: 'Windows' })).toBeInViewport();
  await expect(platforms.getByRole('link', { name: 'Linux' })).toBeInViewport();
  await expect(platforms.getByRole('link', { name: 'Mac' })).toBeInViewport();
  await expect(downloads.locator('article.current')).toHaveCount(0);
});

// asRelease answers the page's /healthz as the real server does, but with a
// release's version, so the page reads its download page as offering an APK.
async function asRelease(page: Page): Promise<void> {
  await page.route('**/healthz', async (route) => {
    const response = await route.fetch();
    const body = (await response.json()) as Record<string, unknown>;
    await route.fulfill({ response, json: { ...body, version: releaseVersion, download_page: true } });
  });
}

interface Box {
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
}

async function boxOf(el: Locator, what: string): Promise<Box> {
  const found = await el.boundingBox();
  if (found === null) throw new Error(`${what} has no box`);
  return found;
}

function overlap(a: Box, b: Box): boolean {
  return a.x < b.x + b.width && b.x < a.x + a.width && a.y < b.y + b.height && b.y < a.y + a.height;
}

// reached says whether a tap at the middle of an element reaches it.
function reached(el: Locator): Promise<boolean> {
  return el.evaluate((node) => {
    const r = node.getBoundingClientRect();
    const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
    return at !== null && (at === node || node.contains(at));
  });
}

// expectClear checks that an element lies in the window, is not under the
// band, and is what a tap at its middle reaches.
async function expectClear(page: Page, band: Box | null, el: Locator, what: string): Promise<void> {
  const box = await boxOf(el, what);
  const screen = page.viewportSize();
  if (screen === null) throw new Error('no viewport');
  expect.soft(box.x, `${what} starts in the window`).toBeGreaterThanOrEqual(0);
  expect.soft(box.x + box.width, `${what} ends in the window`).toBeLessThanOrEqual(screen.width + 0.5);
  expect.soft(box.y + box.height, `${what} is above the window's bottom`).toBeLessThanOrEqual(screen.height + 0.5);
  if (band !== null) expect.soft(overlap(band, box), `the band covers ${what}`).toBe(false);
  expect.soft(await reached(el), `a tap on ${what} reaches it`).toBe(true);
}

for (const [size, options] of sizes) {
  test(`P2889 at ${size} the Android app band fits, covers no control, and stays dismissed after a reload`, async ({ meet, world }) => {
    const { page } = await meet(android(options));
    await asRelease(page);
    await signIn(page, world, world.tokens.browser, 'browser-test');
    await openChannel(page, 'general');

    const band = page.getByRole('region', { name: bannerName });
    await expect(band).toBeVisible();
    await expect(band).toContainText(bannerName);
    const download = band.getByRole('link', { name: 'Download app' });
    const dismiss = band.getByRole('button', { name: 'Dismiss Android app banner' });
    await expect(download).toHaveAttribute('href', '/get-conch');

    const screen = page.viewportSize();
    if (screen === null) throw new Error('no viewport');
    const bandBox = await boxOf(band, 'the band');
    expect(bandBox.y, 'the band is at the top').toBeLessThanOrEqual(1);
    expect(bandBox.x + bandBox.width, 'the band fits the width').toBeLessThanOrEqual(screen.width + 0.5);
    for (const [what, control] of [['Download app', download], ['the dismiss button', dismiss]] as const) {
      const box = await boxOf(control, what);
      expect.soft(box.width, `${what} is ${String(box.width)} px wide`).toBeGreaterThanOrEqual(44);
      expect.soft(box.height, `${what} is ${String(box.height)} px high`).toBeGreaterThanOrEqual(44);
      expect.soft(box.x + box.width, `${what} ends in the window`).toBeLessThanOrEqual(screen.width + 0.5);
      expect.soft(await reached(control), `a tap on ${what} reaches it`).toBe(true);
    }
    // A keyboard reaches both controls, and a focused one shows a ring.
    await dismiss.focus();
    await page.keyboard.press('Shift+Tab');
    await expect(download).toBeFocused();
    const ring = await download.evaluate((el) => getComputedStyle(el).outlineStyle);
    expect.soft(ring, 'Download app shows focus').not.toBe('none');
    await expectFits(page, `${size} with the band`);

    // Chat: the top bar, the composer and the main navigation are clear.
    await expectClear(page, bandBox, page.getByRole('banner'), 'the top bar');
    await expectClear(page, bandBox, page.getByLabel('Message #general'), 'the message box');
    await expectClear(page, bandBox, page.getByRole('button', { name: 'Send', exact: true }), 'Send');
    for (const view of ['Chat', 'Channels', 'Voice'] as const) {
      await expectClear(page, bandBox, mainNav(page).getByRole('button', { name: view, exact: true }), `the ${view} tab`);
    }
    // Voice: whatever the view offers (Join voice where voice is set up) is clear.
    await showView(page, 'Voice');
    const voice = page.getByRole('region', { name: 'Voice', exact: true });
    for (const control of await voice.getByRole('button').filter({ visible: true }).all()) {
      await expectClear(page, bandBox, control, `the Voice view's ${(await control.textContent()) ?? 'button'}`);
    }
    await showView(page, 'Chat');
    const { scroll, inner } = await page.evaluate(() => ({ scroll: document.documentElement.scrollHeight, inner: window.innerHeight }));
    expect(scroll, 'the document does not scroll with the band').toBeLessThanOrEqual(inner);

    // Invite someone's form opens under the top bar, wherever the band puts
    // it: the toggle, Members and Settings stay reachable, and a tap on the
    // toggle closes it again.
    const invites = page.getByRole('region', { name: 'Invites' });
    const toggle = invites.getByRole('button', { name: 'Invite someone' });
    await toggle.tap();
    const form = page.locator('#invites-body');
    await expect(form).toBeVisible();
    const formBox = await boxOf(form, 'the invite form');
    const barBox = await boxOf(page.getByRole('banner'), 'the top bar');
    expect.soft(formBox.y, 'the invite form opens under the top bar').toBeGreaterThanOrEqual(barBox.y + barBox.height - 0.5);
    for (const [what, control] of [
      ['Invite someone', toggle],
      ['Members', page.getByRole('button', { name: 'Members', exact: true })],
      ['Settings', page.getByRole('button', { name: /^Settings/ })],
    ] as const) {
      expect.soft(await reached(control), `with the invite form open, a tap on ${what} reaches it`).toBe(true);
    }
    await toggle.tap();
    await expect(form).toBeHidden();

    await dismiss.tap();
    await expect(band).toHaveCount(0);
    await page.reload();
    await expect(page.getByRole('status', { name: 'Status' })).toContainText('Connected');
    await expect(page.getByLabel('Message #general')).toBeVisible();
    // The server has answered (Settings offers the download page) before the
    // band's absence counts.
    await page.getByRole('button', { name: /^Settings/ }).tap();
    await expect(page.getByRole('dialog', { name: 'Settings' }).getByRole('link', { name: 'Get the apps' })).toHaveAttribute('href', '/get-conch');
    await expect(page.getByRole('region', { name: bannerName })).toHaveCount(0);
  });
}

// An Android tablet, and a phone on its side: 700 px and wider is the wide
// layout, where the band is the same one over the top bar.
const wideSizes: readonly (readonly [string, BrowserContextOptions])[] = [
  ['800×1280', { viewport: { width: 800, height: 1280 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true }],
  ['844×390', { viewport: { width: 844, height: 390 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true }],
];

for (const [size, options] of wideSizes) {
  test(`P2889 at ${size} on Android the band fits and covers nothing`, async ({ meet, world }) => {
    const { page } = await meet(android(options));
    await asRelease(page);
    await signIn(page, world, world.tokens.browser, 'browser-test');
    await openChannel(page, 'general');
    const band = page.getByRole('region', { name: bannerName });
    await expect(band).toBeVisible();
    await expect(page.locator('.lobby.phone')).toHaveCount(0);
    await expect(page.locator('.desktop-app-banner'), 'the desktop app is not offered to Android').toHaveCount(0);
    const screen = page.viewportSize();
    if (screen === null) throw new Error('no viewport');
    const bandBox = await boxOf(band, 'the band');
    expect(bandBox.y, 'the band is at the top').toBeLessThanOrEqual(1);
    expect(bandBox.x + bandBox.width, 'the band fits the width').toBeLessThanOrEqual(screen.width + 0.5);
    for (const [what, control] of [
      ['Download app', band.getByRole('link', { name: 'Download app' })],
      ['the dismiss button', band.getByRole('button', { name: 'Dismiss Android app banner' })],
    ] as const) {
      const box = await boxOf(control, what);
      expect.soft(box.width, `${what} is ${String(box.width)} px wide`).toBeGreaterThanOrEqual(44);
      expect.soft(box.height, `${what} is ${String(box.height)} px high`).toBeGreaterThanOrEqual(44);
      expect.soft(await reached(control), `a tap on ${what} reaches it`).toBe(true);
    }
    await expectFits(page, `${size} with the band`);
    await expectClear(page, bandBox, page.getByRole('banner'), 'the top bar');
    for (const [what, control] of [
      ['Invite someone', page.getByRole('region', { name: 'Invites' }).getByRole('button', { name: 'Invite someone' })],
      ['Members', page.getByRole('button', { name: 'Members', exact: true })],
      ['Settings', page.getByRole('button', { name: /^Settings/ })],
      ['the message box', page.getByLabel('Message #general')],
      ['Send', page.getByRole('button', { name: 'Send', exact: true })],
    ] as const) {
      await control.scrollIntoViewIfNeeded();
      await expectClear(page, await boxOf(band, 'the band'), control, what);
    }
  });
}

test.describe('the Android app band in voice, with LiveKit', () => {
  test.use({ actionTimeout: 20_000 });
  let vw: VoiceWorld;
  let stopWorld: (() => void) | undefined;

  test.beforeAll(async ({ }, info) => {
    if (!dockerAvailable()) {
      if (process.env['CI'] !== undefined) throw new Error('the Android app band in voice needs Docker for the pinned LiveKit image, and there is none');
      info.skip(true, 'Docker is not available; this case needs it (it fails, rather than skips, when CI is set)');
      return;
    }
    const { loadWorld } = await import('./world');
    vw = await startVoiceWorld(loadWorld());
    stopWorld = vw.stop;
  });
  test.afterAll(() => {
    stopWorld?.();
  });

  for (const [size, options] of sizes) {
    test(`P2889 at ${size} the band is gone while in voice and back after`, async ({ browser }) => {
      const context = await browser.newContext(android(options));
      try {
        const page = await context.newPage();
        await asRelease(page);
        await signIn(page, vw, vw.bob.token, vw.bob.name);
        await openChannel(page, vw.channel);
        const band = page.getByRole('region', { name: bannerName });
        await expect(band).toBeVisible();

        await showView(page, 'Voice');
        const voice = page.getByRole('region', { name: 'Voice', exact: true });
        const join = voice.getByRole('button', { name: 'Join voice' });
        await expectClear(page, await boxOf(band, 'the band'), join, 'Join voice');
        await join.tap();
        await expect(voice).toContainText(/Connected · #/, { timeout: 30_000 });
        await expect(band, 'the band is gone in voice').toHaveCount(0);

        await showView(page, 'Chat');
        await expectClear(page, null, page.getByLabel(`Message #${vw.channel}`), 'the message box');
        const leave = voice.getByRole('button', { name: 'Leave voice', exact: true });
        await expectClear(page, null, leave, 'Leave voice');
        await expectClear(page, null, voice.getByRole('button', { name: 'Mute', exact: true }), 'Mute');
        await expectFits(page, `${size} in voice`);

        await leave.tap();
        await expect(band, 'the band is back after leaving').toBeVisible({ timeout: 15_000 });
        await expectClear(page, await boxOf(band, 'the band'), page.getByLabel(`Message #${vw.channel}`), 'the message box after leaving');
      } finally {
        await closeAll(context, { runBeforeUnload: true });
      }
    });
  }
});
