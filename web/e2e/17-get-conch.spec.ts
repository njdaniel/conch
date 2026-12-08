// Issue #2594: the public download page at desktop and phone sizes. It can
// scroll vertically, but the visitor's first card should be immediately usable.
import { devices, type BrowserContextOptions } from '@playwright/test';
import { downloadPagePath } from '../src/download';
import { expect, test } from './fixtures';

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
    await page.getByRole('link', { name: 'Get the app' }).click();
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
