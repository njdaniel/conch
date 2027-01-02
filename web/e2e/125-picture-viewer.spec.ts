import type { Page } from '@playwright/test';
import { attach, makeChannel, memberOf } from './api';
import { expect, openChannel, signIn, test } from './fixtures';
import { principalId, type World } from './world';

const filename = 'viewer.png';
const bytesPath = /\/v2\/files\/\d+$/;
const beside = { x: 8, y: 8 };

async function pictureRoom(world: World, page: Page, name: string): Promise<string> {
  const channel = `picture-viewer-${name}`;
  const token = world.tokens.browser;
  await makeChannel(world, channel);
  await memberOf(world, channel, await principalId(world, token), true);
  await signIn(page, world, token, 'browser-test');
  const bytes = await page.evaluate(() => {
    const canvas = document.createElement('canvas');
    canvas.width = canvas.height = 48;
    return atob(canvas.toDataURL('image/png').split(',')[1] ?? '');
  });
  await attach(world, token, channel, 'A picture', [{
    filename, mediaType: 'image/png', bytes: Uint8Array.from(bytes, (byte) => byte.charCodeAt(0)),
  }]);
  return channel;
}

test('a click beside the picture closes it and a drag from inside leaves it open', { tag: '@cross' }, async ({ meet, world }) => {
  const { page } = await meet();
  await openChannel(page, await pictureRoom(world, page, 'focus'));
  const thumbnail = page.getByRole('button', { name: `Enlarge ${filename}` });
  const viewer = page.getByRole('dialog', { name: filename });
  const backdrop = page.locator('.attachment-dialog-backdrop');
  const close = viewer.getByRole('button', { name: 'Close' });
  const download = viewer.getByRole('button', { name: 'Download' });
  const picture = viewer.getByRole('img', { name: filename });
  await thumbnail.click();
  await expect(close).toBeFocused();

  for (const start of [picture, close]) {
    await start.hover();
    await page.mouse.down();
    await page.mouse.move(beside.x, beside.y, { steps: 4 });
    await page.mouse.up();
    await expect(viewer).toBeVisible();
  }
  await backdrop.click({ position: beside });
  await expect(viewer).toBeHidden();
  await expect(thumbnail).toBeFocused();

  await page.keyboard.press('Enter');
  await expect(close).toBeFocused();
  await page.keyboard.press('Tab');
  await expect(download).toBeFocused();
  await page.keyboard.press('Shift+Tab');
  await expect(close).toBeFocused();
  await picture.click();
  await page.keyboard.press('Shift+Tab');
  await expect(close).toBeFocused();
  await picture.click();
  await page.keyboard.press('Escape');
  await expect(viewer).toBeHidden();
  await expect(thumbnail).toBeFocused();
});

test('a failed download is announced in the viewer', { tag: '@cross' }, async ({ meet, world }) => {
  const { page } = await meet();
  await openChannel(page, await pictureRoom(world, page, 'error'));
  await page.getByRole('button', { name: `Enlarge ${filename}` }).click();
  const viewer = page.getByRole('dialog', { name: filename });
  await page.route(bytesPath, (route) => route.abort(), { times: 1 });
  await viewer.getByRole('button', { name: 'Download' }).click();
  await expect(viewer.getByRole('alert')).toHaveText('Download unavailable. Try again.');
  await expect(page.getByText('Download unavailable. Try again.', { exact: true })).toHaveCount(1);
  await page.keyboard.press('Escape');
  await expect(viewer).toBeHidden();
  await expect(page.getByText('Download unavailable. Try again.', { exact: true })).toHaveCount(0);

  await page.getByRole('button', { name: `Enlarge ${filename}` }).click();
  await page.route(bytesPath, (route) => route.fulfill({ status: 404 }), { times: 1 });
  await viewer.getByRole('button', { name: 'Download' }).click();
  await expect(viewer.getByRole('alert')).toHaveText('Attachment unavailable. Try downloading it again.');
  await expect(viewer.getByRole('img')).toHaveCount(0);
  await expect(page.getByRole('button', { name: `Retry ${filename}` })).toHaveCount(0);
});

test('a successful download repairs a preview whose request was cut', { tag: '@cross' }, async ({ meet, world }) => {
  const { page } = await meet();
  const channel = await pictureRoom(world, page, 'recovery');
  let reads = 0;
  await page.route(bytesPath, (route) => ++reads === 1 ? route.abort() : route.continue());
  await openChannel(page, channel);
  await expect(page.getByText('Attachment unavailable. Try downloading it again.')).toBeVisible();
  await expect(page.getByRole('button', { name: `Retry ${filename}` })).toBeVisible();
  expect(reads).toBe(1);
  const download = page.waitForEvent('download');
  await page.getByRole('button', { name: 'Download' }).click();
  expect((await download).suggestedFilename()).toBe(filename);
  const thumbnail = page.getByRole('button', { name: `Enlarge ${filename}` });
  await expect(thumbnail.locator('img')).toHaveJSProperty('naturalWidth', 48);
  expect(reads).toBe(3);

  await page.route(bytesPath, (route) => route.abort(), { times: 1 });
  await page.reload();
  await page.getByRole('button', { name: `Retry ${filename}` }).press('Enter');
  await expect(thumbnail).toBeFocused();

  for (const status of [403, 404]) {
    await page.route(bytesPath, (route) => route.fulfill({ status }), { times: 1 });
    await page.reload();
    await expect(page.getByText('Attachment unavailable. Try downloading it again.')).toBeVisible();
    await expect(page.getByRole('button', { name: `Retry ${filename}` })).toHaveCount(0);
  }
});
