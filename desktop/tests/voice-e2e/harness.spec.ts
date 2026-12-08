import { writeFile } from 'node:fs/promises';
import { chromium, expect, test } from '@playwright/test';

import { livePage } from '../smoke/launch.ts';
import { launchSharer, readyLiveKit } from './harness.ts';

test('the packaged desktop and the browser watcher start beside LiveKit', async ({ page }, info) => {
  const origin = await readyLiveKit();

  const app = launchSharer();
  try {
    const browser = await chromium.connectOverCDP(await app.cdpUrl());
    try {
      const desktop = await livePage(browser);
      await expect(desktop.getByLabel('Server address')).toBeVisible();
      await expect.poll(app.output, { message: 'Electron can see the real ScreenCast portal' })
        .toContain('screen share: the screen-cast portal answered');
      const response = await page.goto(origin.href);
      expect(response?.ok()).toBe(true);
    } finally {
      await browser.close();
    }
  } catch (error) {
    await writeFile(info.outputPath('desktop-output.log'), app.output());
    throw error;
  } finally {
    await app.stop();
  }
});
