import type { Page } from '@playwright/test';
import { createChannelResponseV1, type CreateChannelRequestV1 } from '../src/schema/channel';
import { createCredentialResponseV1, createPrincipalResponse, type CreateCredentialRequestV1, type CreatePrincipalRequest } from '../src/schema/credential';
import { AVATAR_SIZE } from '../src/schema/generated';
import { memberOf } from './api';
import { expect, expectFits, messages, openChannel, phoneSizes, say, signIn, test } from './fixtures';
import { ok, type World } from './world';

const buffer = (globalThis as unknown as { Buffer: { from(bytes: readonly number[]): Uint8Array<ArrayBuffer> } }).Buffer;

async function member(world: World, secrets: string[], name: string) {
  const principal: CreatePrincipalRequest = { kind: 'human', name };
  const { id } = (await ok(world, world.tokens.operator, 'POST', '/v0/principals', createPrincipalResponse, principal)).principal;
  const credential: CreateCredentialRequestV1 = { label: name };
  const { token } = await ok(world, world.tokens.operator, 'POST', `/v1/principals/${String(id)}/credentials`, createCredentialResponseV1, credential);
  secrets.push(token);
  return { id, name, token };
}

// Two blocks of colour make a quarter-turn easy to recognize in the preview.
async function generatedPicture(page: Page, media: 'image/jpeg' | 'image/png'): Promise<number[]> {
  return page.evaluate((type) => {
    const canvas = document.createElement('canvas');
    canvas.width = 128;
    canvas.height = 64;
    const context = canvas.getContext('2d');
    if (context === null) throw new Error('No canvas');
    context.fillStyle = '#f00';
    context.fillRect(0, 0, 64, 64);
    context.fillStyle = '#00f';
    context.fillRect(64, 0, 64, 64);
    return Array.from(atob(canvas.toDataURL(type).split(',')[1] ?? ''), (character) => character.charCodeAt(0));
  }, media);
}

test('P2708 the profile picture picker has a 44 px touch target on a phone', { tag: '@cross' }, async ({ browserName, meet, world, secrets }) => {
  const person = await member(world, secrets, `avatar-picker-${Date.now().toString(36)}`);
  const { page } = await meet({ ...phoneSizes[2][1], isMobile: browserName !== 'firefox' });
  await signIn(page, world, person.token, person.name);
  await page.getByRole('button', { name: /^Settings/ }).tap();
  const drawer = page.getByRole('dialog', { name: 'Settings' });
  const settings = drawer.getByRole('region', { name: 'Profile picture' });
  const label = settings.locator('label[for]');
  await label.scrollIntoViewIfNeeded();
  const { top, height } = await label.evaluate((element) => {
    const rect = element.getBoundingClientRect();
    return { top: rect.top, height: rect.height };
  });
  const headerBottom = await drawer.locator('.drawer-head').evaluate((element) => element.getBoundingClientRect().bottom);
  expect(height).toBeGreaterThanOrEqual(44);
  expect(top, 'the sticky Settings header clears the picker').toBeGreaterThanOrEqual(headerBottom);
  await expect(label).toHaveText('Choose picture...');
  await expect(label).toBeInViewport({ ratio: 1 });
  await expect(settings.getByRole('img', { name: 'No profile picture' })).toBeInViewport({ ratio: 1 });
  await expectFits(page, 'Settings picture picker at 390 px');
  expect(await drawer.evaluate((element) => element.scrollWidth - element.clientWidth), 'Settings drawer horizontal overflow').toBeLessThanOrEqual(0);

  const picker = settings.getByLabel('Choose picture...');
  await expect(picker).toHaveCSS('clip-path', 'inset(50%)');
  await picker.focus();
  await page.keyboard.press('Shift+Tab');
  await page.keyboard.press('Tab');
  await expect(picker).toBeFocused();
  await expect(label).toHaveCSS('outline-style', 'solid');
  await Promise.all([page.waitForEvent('filechooser'), page.keyboard.press('Enter')]);
});

test('a phone crop becomes a profile picture on a second browser and removal restores the initial', { tag: '@cross' }, async ({ browserName, meet, world, secrets }) => {
  const channel = `avatars-${Date.now().toString(36)}`;
  const author = await member(world, secrets, `ada-${channel}`);
  const reader = await member(world, secrets, `bea-${channel}`);
  const room: CreateChannelRequestV1 = { name: channel, visibility: 'private' };
  await ok(world, world.tokens.operator, 'POST', '/v1/channels', createChannelResponseV1, room);
  await memberOf(world, channel, author.id, true);
  await memberOf(world, channel, reader.id, true);

  const { page: phone } = await meet({ ...phoneSizes[0][1], isMobile: browserName !== 'firefox' });
  const { page: other } = await meet();
  await signIn(phone, world, author.token, author.name);
  await signIn(other, world, reader.token, reader.name);
  await openChannel(phone, channel);
  await openChannel(other, channel);

  await phone.getByRole('button', { name: /^Settings/ }).tap();
  const drawer = phone.getByRole('dialog', { name: 'Settings' });
  const settings = drawer.getByRole('region', { name: 'Profile picture' });
  const picker = settings.getByLabel('Choose picture...');
  const preview = drawer.getByRole('img', { name: 'Picture crop preview' });
  const jpeg = await generatedPicture(phone, 'image/jpeg');
  // Insert an APP1 TIFF orientation 6 (quarter-turn clockwise) after SOI.
  jpeg.splice(2, 0, 0xff, 0xe1, 0, 34,
    69, 120, 105, 102, 0, 0, 77, 77, 0, 42, 0, 0, 0, 8,
    0, 1, 1, 18, 0, 3, 0, 0, 0, 1, 0, 6, 0, 0, 0, 0, 0, 0);
  const [chooser] = await Promise.all([
    phone.waitForEvent('filechooser'),
    settings.getByText('Choose picture...', { exact: true }).tap(),
  ]);
  await chooser.setFiles({ name: 'portrait.jpg', mimeType: 'image/jpeg', buffer: buffer.from(jpeg) });
  await expect(preview).toBeVisible();
  const colours = await preview.evaluate((element) => {
    if (!(element instanceof HTMLCanvasElement)) throw new Error('Expected a canvas');
    const context = element.getContext('2d');
    if (context === null) throw new Error('No canvas');
    const [topRed = 0, , topBlue = 0] = context.getImageData(256, 64, 1, 1).data;
    const [bottomRed = 0, , bottomBlue = 0] = context.getImageData(256, 448, 1, 1).data;
    return [topRed > topBlue, bottomBlue > bottomRed];
  });
  expect(colours).toEqual([true, true]);

  const png = buffer.from(await generatedPicture(phone, 'image/png'));
  await picker.setInputFiles({ name: 'profile.png', mimeType: 'image/png', buffer: png });
  await expect(preview).toBeVisible();
  await drawer.getByRole('slider', { name: 'Zoom' }).press('ArrowRight');
  await drawer.getByRole('slider', { name: 'Horizontal position' }).press('ArrowLeft');
  await expectFits(phone, 'Settings picture crop at 320 px');
  expect(await drawer.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(true);

  const path = `/v1/principals/${String(author.id)}/avatar`;
  const uploading = phone.waitForRequest((req) => req.url().endsWith(path) && req.method() === 'PUT');
  await drawer.getByRole('button', { name: 'Save picture' }).tap();
  const upload = await uploading;
  expect(upload.headers()['content-type']).toBe('image/png');
  // Playwright does not expose a Blob request body, so the upload is checked
  // through the server's answer: the PrincipalAvatarV1 it stored, which the
  // server always re-renders at AVATAR_SIZE.
  const answer = await upload.response();
  if (answer === null) throw new Error('No upload answer');
  expect(answer.status()).toBe(200);
  const stored: unknown = await answer.json();
  if (typeof stored !== 'object' || stored === null || !('width' in stored) || !('height' in stored)) throw new Error('Not an avatar answer');
  expect([stored.width, stored.height]).toEqual([AVATAR_SIZE, AVATAR_SIZE]);
  await expect(drawer.getByText('Profile picture saved.')).toBeVisible();
  await expect(drawer.locator('.who .avatar img')).toHaveAttribute('src', /^blob:/);
  await expect(settings.getByRole('img', { name: 'Current profile picture' }).locator('img')).toHaveAttribute('src', /^blob:/);
  await drawer.getByRole('button', { name: 'Close', exact: true }).tap();
  await expect(phone.locator('.status .avatar img')).toHaveAttribute('src', /^blob:/);

  const message = `A message with a picture in ${channel}`;
  await say(phone, channel, message);
  const row = messages(other).getByRole('listitem').filter({ hasText: message });
  await expect(row.locator('.avatar img')).toHaveAttribute('src', /^blob:/);

  await phone.getByRole('button', { name: /^Settings/ }).tap();
  await drawer.getByRole('button', { name: 'Remove picture', exact: true }).tap();
  await expect(drawer.getByText('Remove your profile picture?')).toBeVisible();
  const removing = phone.waitForRequest((req) => req.url().endsWith(path) && req.method() === 'DELETE');
  await drawer.getByRole('button', { name: 'Yes, remove picture' }).tap();
  await removing;
  await expect(drawer.getByText('Profile picture removed.')).toBeVisible();
  await expect(drawer.locator('.who .avatar')).toHaveAttribute('data-initial', 'A');
  await expect(settings.getByRole('img', { name: 'No profile picture' })).toBeVisible();
  await expect(row.locator('.avatar')).toHaveAttribute('data-initial', 'A');
  await expect(row.locator('.avatar img')).toHaveCount(0);
});
