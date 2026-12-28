// Issue #2594: the public download page at desktop and phone sizes. It can
// scroll vertically, but the visitor's first card should be immediately usable.
// Issue #2831: a signed-in member can reach it from Settings without scrolling.
import { devices, type BrowserContextOptions, type Locator } from '@playwright/test';
import { downloadPagePath } from '../src/download';
import { expect, phoneSizes, signIn, test } from './fixtures';

const sizes: readonly (readonly [string, BrowserContextOptions])[] = [
  ['Windows', { viewport: { width: 1440, height: 900 }, userAgent: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64)' }],
  ['Linux', { viewport: { width: 1215, height: 900 }, userAgent: 'Mozilla/5.0 (X11; Linux x86_64)' }],
  ['iPhone', devices['iPhone 13']],
  ['Android', { ...devices['Pixel 7'], viewport: { width: 320, height: 640 } }],
];

for (const [platform, options] of sizes) {
  test(`P2594 ${platform} downloads come first and all controls fit`, async ({ meet, world }) => {
    const { page } = await meet(options);
    await page.goto(world.appUrl);
    const signInLink = platform === 'Android' ? 'Get the Conch Android app' : 'Get the app';
    await page.getByRole('link', { name: signInLink }).click();
    await expect(page).toHaveURL(`${world.origin}${downloadPagePath}`);
    await expect(page.getByRole('heading', { level: 1, name: 'Get Conch' })).toBeVisible();

    const cards = page.getByRole('article');
    await expect(cards).toHaveCount(6);
    await expect(cards.first().getByRole('heading', { name: platform })).toBeVisible();
    await expect(cards.first().getByRole('link').first()).toBeInViewport({ ratio: 1 });
    await expect(page.getByRole('article', { name: 'iPhone' })).toContainText('Native app coming soon');
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(options.viewport?.width ?? 0);

    for (const card of await cards.all()) {
      const steps = await card.getByRole('listitem').count();
      expect(steps).toBeGreaterThanOrEqual(3);
      expect(steps).toBeLessThanOrEqual(4);
      await expect(card.getByRole('link', { name: /guide$/u })).toHaveAttribute('href', /^https:\/\/github\.com\/njdaniel\/conch\/blob\//u);
      for (const link of await card.getByRole('link').all()) {
        await link.scrollIntoViewIfNeeded();
        await expect(link).toBeInViewport({ ratio: 1 });
        const hit = await link.evaluate((el) => {
          const box = el.getBoundingClientRect();
          return {
            height: box.height,
            covered: !el.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2)),
          };
        });
        expect(hit.height).toBeGreaterThanOrEqual(44);
        expect(hit.covered).toBe(false);
      }
    }

    await page.getByRole('link', { name: 'Open Conch in your browser' }).click();
    await expect(page).toHaveURL(world.appUrl);
  });
}

const settingsSizes: readonly (readonly [string, BrowserContextOptions])[] = [
  phoneSizes[2],
  ['1440×900', { viewport: { width: 1440, height: 900 } }],
];

for (const [size, options] of settingsSizes) {
  test(`P2831 the signed-in browser reaches downloads from Settings at ${size}`, async ({ meet, world }) => {
    const { context, page } = await meet({ ...options, reducedMotion: 'reduce' });
    let releaseHealth = () => {};
    const healthHeld = new Promise<void>((resolve) => {
      releaseHealth = resolve;
    });
    await page.route('**/healthz', async (route) => {
      await healthHeld;
      await route.continue();
    });

    const activate = (control: Locator) => options.hasTouch ? control.tap() : control.click();
    const settings = page.getByRole('dialog', { name: 'Settings' });
    const download = settings.getByRole('link', { name: 'Get the apps', exact: true });
    const changeName = settings.getByRole('button', { name: 'Change your name', exact: true });
    const changeNameTop = () => changeName.evaluate((el) => el.getBoundingClientRect().top);
    let topBeforeHealth: number;
    try {
      await signIn(page, world, world.tokens.browser, 'browser-test');
      await activate(page.getByRole('button', { name: /^Settings(?:, signed in as .+)?$/ }));
      await expect(download).toHaveCount(0);
      topBeforeHealth = await changeNameTop();
    } finally {
      releaseHealth();
    }

    // Check before Playwright's activation can scroll the link into view.
    await expect(download).toBeInViewport({ ratio: 1 });
    expect(await changeNameTop(), 'the download link leaves the account controls in place').toBe(topBeforeHealth);
    const hit = await download.evaluate((el) => {
      const box = el.getBoundingClientRect();
      return {
        height: box.height,
        covered: !el.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2)),
      };
    });
    expect(hit.height).toBeGreaterThanOrEqual(44);
    expect(hit.covered, 'the center of the download link receives pointer input').toBe(false);

    const lobbyUrl = page.url();
    const [tab] = await Promise.all([context.waitForEvent('page'), activate(download)]);
    await expect(tab).toHaveURL(`${world.origin}${downloadPagePath}`);
    await expect(tab.getByRole('heading', { level: 1, name: 'Get Conch' })).toBeVisible();
    await expect(page).toHaveURL(lobbyUrl);
    await expect(settings).toBeVisible();
  });
}
