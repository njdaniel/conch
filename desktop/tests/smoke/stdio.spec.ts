import { setTimeout as delay } from 'node:timers/promises';

import { chromium, expect, test, type Browser } from '@playwright/test';

import { askToQuit, launch, livePage, privateDir, removeDir } from './launch.ts';

test('quits within five seconds after logging with closed output pipes', async () => {
  const userData = privateDir('conch-stdio-');
  const app = launch({ userData, debugPort: true });
  let browser: Browser | undefined;
  try {
    browser = await chromium.connectOverCDP(await app.cdpUrl());
    const page = await livePage(browser);
    await expect(page.getByLabel('Server address')).toBeVisible();

    app.child.stdout?.destroy();
    app.child.stderr?.destroy();
    await page.evaluate(async () => {
      const report = window.conchDesktop?.reportVoiceDiagnostic;
      if (report === undefined) throw new Error('the diagnostic bridge is missing');
      await report('sdk-warning');
    });

    expect(askToQuit(app.child)).toBe(true);
    const exited = await Promise.race([app.exited, delay(5_000, null, { ref: false })]);
    expect(exited, 'the app kept running after it was asked to quit').not.toBeNull();
  } finally {
    await app.stop();
    await browser?.close();
    removeDir(userData);
  }
});
