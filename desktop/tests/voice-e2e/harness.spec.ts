import { chromium, expect, test, type Browser } from '@playwright/test';

import { livePage } from '../smoke/launch.ts';
import { launchSharer, readyLiveKit, stopSharer } from './harness.ts';

test('the packaged desktop and the browser watcher start beside LiveKit', async ({ page }, info) => {
  const origin = await readyLiveKit();

  const app = launchSharer();
  let browser: Browser | undefined;
  try {
    browser = await chromium.connectOverCDP(await app.cdpUrl());
    const desktop = await livePage(browser);
    await expect(desktop.getByLabel('Server address')).toBeVisible();
    await expect.poll(app.output, { message: 'Electron can see the real ScreenCast portal' })
      .toContain('screen share: the screen-cast portal answered');
    const response = await page.goto(origin.href);
    expect(response?.ok()).toBe(true);
  } finally {
    await stopSharer(app, info, browser);
  }
});
